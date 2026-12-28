package app

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/knothhe/passpine/client/vault"
)

var (
	ErrKeyFileTooLarge = errors.New("key file exceeds size limit")
	ErrNotKeyFile      = errors.New("no key or certificate recognized")
	ErrFileExists      = errors.New("destination file already exists")

	errKeyEntry    = errors.New("entry is a key file")
	errKeyName     = errors.New("key would no longer be recognized under this name")
	errBinaryEntry = errors.New("entry is not text")
	errKeyFileRead = errors.New("key file cannot be read")
	errKeyExport   = errors.New("key file cannot be written")
)

// KeyImport selects one file on this computer and the entry to store it in.
type KeyImport struct {
	Source string `json:"source"`
	Entry  string `json:"entry"`
}

// KeyFile describes a selected file without its contents. Code explains why a
// file cannot be imported; Saved marks files that are already in the vault.
type KeyFile struct {
	Source string         `json:"source"`
	Entry  string         `json:"entry"`
	Key    *vault.KeyInfo `json:"key,omitempty"`
	Code   string         `json:"code,omitempty"`
	Saved  bool           `json:"saved,omitempty"`
}

// ReadKeyFile reads a whole user-selected file, or fails when it exceeds the
// limit. The file itself is only opened for reading.
func ReadKeyFile(name string) ([]byte, error) {
	// Opening a pipe or device could block, so check the type first.
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errKeyFileRead
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errKeyFileRead
	}
	return ReadKey(file)
}

// ReadKey reads key content up to the import limit and never truncates it.
func ReadKey(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, vault.MaxKeyFileSize+1))
	if err != nil {
		clear(data)
		return nil, err
	}
	if len(data) > vault.MaxKeyFileSize {
		clear(data)
		return nil, ErrKeyFileTooLarge
	}
	return data, nil
}

// WriteKeyFile exports key content to a file only the current user can read.
// Without replace it creates the destination exclusively and writes to it
// directly, so no second plaintext file ever exists.
func WriteKeyFile(name string, data []byte, replace bool) (err error) {
	if !filepath.IsAbs(name) {
		return errKeyExport
	}
	if replace {
		return writePrivate(name, data, false)
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return ErrFileExists
	}
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(name)
		}
	}()
	if err = restrictPrivateFile(file); err != nil {
		return err
	}
	if _, err = file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

// KeyEntryName proposes a portable entry name for a file. Bare Base64 or hex
// keys need a key extension to be told apart from passwords, so one is added
// when the file has none.
func KeyEntryName(source string, raw string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`\/:`, r) || r == '\u2028' || r == '\u2029' {
			return '-'
		}
		return r
	}, filepath.Base(source))
	name = strings.TrimRight(strings.TrimLeft(name, ".- "), ". ")
	if name == "" {
		name = "key"
	}
	if vault.ClassifyKey(name, raw) == nil {
		extension := ".key"
		if strings.Contains(strings.ToLower(name), "pub") {
			extension = ".pub"
		}
		if vault.ClassifyKey(name+extension, raw) != nil {
			name += extension
		}
	}
	return name
}

func (s *Service) inspectKeys(r Request) (Data, error) {
	if !s.active.Status().Unlocked {
		return Data{}, vault.ErrLocked
	}
	if r.KeyImports == nil {
		return Data{}, ErrNotKeyFile
	}
	out := Data{KeyFiles: []KeyFile{}}
	for _, item := range *r.KeyImports {
		file := KeyFile{Source: item.Source}
		if raw, err := ReadKeyFile(item.Source); err != nil {
			file.Entry, file.Code = KeyEntryName(item.Source, ""), keyFileCode(err)
		} else {
			file.Entry = KeyEntryName(item.Source, string(raw))
			if file.Key = vault.ClassifyKey(file.Entry, string(raw)); file.Key == nil {
				file.Code = "not_key"
			}
			clear(raw)
		}
		if r.Destination != "" {
			file.Entry = path.Join(r.Destination, file.Entry)
		}
		out.KeyFiles = append(out.KeyFiles, file)
	}
	return out, nil
}

// importKeys checks every file before saving the first one, so an ordinary
// mistake leaves the vault unchanged.
func (s *Service) importKeys(r Request) (Data, error) {
	if r.KeyImports == nil || len(*r.KeyImports) == 0 {
		return Data{}, ErrNotKeyFile
	}
	if !s.active.Status().Unlocked {
		return Data{}, vault.ErrLocked
	}
	entries, err := s.active.List()
	if err != nil {
		return Data{}, err
	}
	// Some supported file systems ignore case.
	used := map[string]bool{}
	for _, entry := range entries {
		used[strings.ToLower(entry.Path)] = true
	}
	out := Data{KeyFiles: []KeyFile{}}
	contents := []string{}
	for _, item := range *r.KeyImports {
		file := KeyFile{Source: item.Source, Entry: item.Entry}
		var fail error
		raw, readErr := ReadKeyFile(item.Source)
		switch {
		case readErr != nil:
			file.Code = keyFileCode(readErr)
			fail = errKeyFileRead
			if errors.Is(readErr, ErrKeyFileTooLarge) {
				fail = readErr
			}
		case vault.ValidatePath(item.Entry) != nil:
			fail = vault.ErrPath
		case used[strings.ToLower(item.Entry)]:
			fail = vault.ErrExists
		default:
			if file.Key = vault.ClassifyKey(item.Entry, string(raw)); file.Key == nil {
				fail = ErrNotKeyFile
				if vault.ClassifyKey(KeyEntryName(item.Source, string(raw)), string(raw)) != nil {
					fail = errKeyName
				}
			}
		}
		if fail != nil {
			if file.Code == "" {
				file.Code, _ = classify(fail)
			}
			if err == nil {
				err = fail
			}
		}
		used[strings.ToLower(item.Entry)] = true
		contents = append(contents, string(raw))
		clear(raw)
		out.KeyFiles = append(out.KeyFiles, file)
	}
	if err != nil {
		return out, err
	}
	saved := 0
	for i := range out.KeyFiles {
		file := &out.KeyFiles[i]
		if _, err = s.active.Save(file.Entry, contents[i], ""); err != nil {
			file.Code, _ = classify(err)
			break
		}
		file.Saved = true
		saved++
	}
	if saved != 0 {
		s.autoSync()
	}
	return out, err
}

func (s *Service) exportKey(r Request) error {
	generation, err := s.active.SessionGeneration()
	if err != nil {
		return err
	}
	doc, err := s.active.Read(r.Entry)
	if err != nil {
		return err
	}
	if r.Revision != "" && r.Revision != doc.Revision {
		return vault.ErrConflict
	}
	if doc.Key == nil && vault.IsText(doc.Raw) {
		return ErrNotKeyFile
	}
	data := []byte(doc.Raw)
	defer clear(data)
	// A lock that arrives before the write starts cancels the export.
	return s.active.WithSession(generation, func() error {
		err := WriteKeyFile(r.Destination, data, false)
		if err != nil && !errors.Is(err, ErrFileExists) {
			// System errors contain the local path.
			return errKeyExport
		}
		return err
	})
}

func keyFileCode(err error) string {
	code, _ := classify(err)
	if code == "operation_failed" {
		return "unreadable"
	}
	return code
}

// checkContentEdit protects entries that text editing would damage.
func (s *Service) checkContentEdit(r Request, source string) error {
	destination := r.Destination
	if destination == "" {
		destination = r.Entry
	}
	if vault.ClassifyKey(r.Entry, r.Contents) != nil && vault.ClassifyKey(destination, r.Contents) == nil {
		return errKeyName
	}
	if source != "browser" || r.Revision == "" {
		return nil
	}
	// The browser protocol is JSON and cannot carry arbitrary bytes.
	doc, err := s.active.Read(r.Entry)
	if err != nil {
		return err
	}
	if doc.Revision != r.Revision {
		return vault.ErrConflict
	}
	if doc.Key != nil {
		return errKeyEntry
	}
	if !vault.IsText(doc.Raw) {
		return errBinaryEntry
	}
	return nil
}
