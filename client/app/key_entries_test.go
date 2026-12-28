package app

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/knothhe/passpine/client/internal/keyfixture"
	"github.com/knothhe/passpine/client/vault"
)

func writeFixture(t *testing.T, name string, data []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func importFixture(t *testing.T, s *Service, entry string, data []byte) Data {
	t.Helper()
	must(t, s, Request{Action: "import-keys", KeyImports: &[]KeyImport{{Source: writeFixture(t, "source", data), Entry: entry}}})
	return must(t, s, Request{Action: "fetch", Entry: entry})
}

func TestKeyFilesImportAndExportUnchanged(t *testing.T) {
	s := testService(t)
	directory := t.TempDir()
	files := keyfixture.Files(t)
	selected := []KeyImport{}
	for _, file := range files {
		source := filepath.Join(directory, file.Name)
		if err := os.WriteFile(source, file.Data, 0o600); err != nil {
			t.Fatal(err)
		}
		selected = append(selected, KeyImport{Source: source})
	}
	inspected := must(t, s, Request{Action: "inspect-keys", Destination: "Keys", KeyImports: &selected})
	if inspected.Contents != "" || len(inspected.KeyFiles) != len(files) {
		t.Fatal("inspection returned contents or lost files")
	}
	for i, file := range inspected.KeyFiles {
		if file.Code != "" || file.Entry != "Keys/"+files[i].Name || string(file.Key.Role) != files[i].Role {
			t.Fatalf("inspected %+v", file)
		}
		selected[i].Entry = file.Entry
	}
	must(t, s, Request{Action: "import-keys", KeyImports: &selected})
	out := t.TempDir()
	for _, file := range files {
		target := filepath.Join(out, file.Name)
		must(t, s, Request{Action: "export-key", Entry: "Keys/" + file.Name, Destination: target})
		got, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(got, file.Data) {
			t.Fatalf("%s changed: %v", file.Name, err)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v", file.Name, info.Mode())
		}
		if source, err := os.ReadFile(filepath.Join(directory, file.Name)); err != nil || !bytes.Equal(source, file.Data) {
			t.Fatalf("import changed the source file: %v", err)
		}
	}
	if left, _ := os.ReadDir(out); len(left) != len(files) {
		t.Fatalf("export left %d files, want %d", len(left), len(files))
	}
	for _, entry := range must(t, s, Request{Action: "list"}).Entries {
		if !entry.Key && entry.Name != "id_ed25519_locked" {
			t.Errorf("%s is not marked as a key", entry.Path)
		}
	}
}

func TestKeyExportNeverReplacesFiles(t *testing.T) {
	s := testService(t)
	importFixture(t, s, "bundle.p12", keyfixture.PKCS12(t))
	target := writeFixture(t, "bundle.p12", []byte("existing"))
	r := s.Execute(Request{Action: "export-key", Entry: "bundle.p12", Destination: target})
	if r.Code != "file_exists" || strings.Contains(r.Message, target) {
		t.Fatalf("export = %s %s", r.Code, r.Message)
	}
	if got, _ := os.ReadFile(target); string(got) != "existing" {
		t.Fatal("existing file was changed")
	}
	missing := filepath.Join(t.TempDir(), "missing", "bundle.p12")
	if r = s.Execute(Request{Action: "export-key", Entry: "bundle.p12", Destination: missing}); r.Code != "export_failed" || strings.Contains(r.Message, missing) {
		t.Fatalf("export = %s %s", r.Code, r.Message)
	}
	if r = s.Execute(Request{Action: "export-key", Entry: "bundle.p12", Destination: "relative.p12"}); r.Code != "export_failed" {
		t.Fatalf("relative export = %s", r.Code)
	}
	if r = s.Execute(Request{Action: "export-key", Entry: "bundle.p12", Revision: "stale", Destination: filepath.Join(t.TempDir(), "x")}); r.Code != "revision_conflict" {
		t.Fatalf("stale export = %s", r.Code)
	}
	must(t, s, Request{Action: "save", Entry: "login", Contents: "pw\n", Mode: "create"})
	if r = s.Execute(Request{Action: "export-key", Entry: "login", Destination: filepath.Join(t.TempDir(), "x")}); r.Code != "not_key" {
		t.Fatalf("login export = %s", r.Code)
	}
	// Explicit replacement is only available to the command line.
	if err := WriteKeyFile(target, []byte("new"), true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "new" {
		t.Fatal("explicit replacement failed")
	}
}

func TestKeyImportValidatesEverythingFirst(t *testing.T) {
	s := testService(t)
	must(t, s, Request{Action: "save", Entry: "taken.key", Contents: "login\n", Mode: "create"})
	key := keyfixture.Files(t)[0].Data
	good := KeyImport{Source: writeFixture(t, "good.key", key), Entry: "good.key"}
	large := writeFixture(t, "large.p12", make([]byte, vault.MaxKeyFileSize+1))
	for _, test := range []struct {
		name string
		item KeyImport
		code string
	}{
		{"existing entry", KeyImport{good.Source, "Taken.key"}, "already_exists"},
		{"same name twice", KeyImport{good.Source, "GOOD.key"}, "already_exists"},
		{"unsafe name", KeyImport{good.Source, "../good.key"}, "invalid_path"},
		{"too large", KeyImport{large, "large.p12"}, "too_large"},
		{"missing file", KeyImport{filepath.Join(t.TempDir(), "gone"), "gone.key"}, "unreadable"},
		{"directory", KeyImport{t.TempDir(), "directory.key"}, "unreadable"},
		{"not a key", KeyImport{writeFixture(t, "notes.txt", []byte("hello\n")), "notes"}, "not_key"},
		{"empty file", KeyImport{writeFixture(t, "empty.key", nil), "empty.key"}, "not_key"},
		{"password-like name", KeyImport{good.Source, "github.com"}, "key_name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := s.Execute(Request{Action: "import-keys", KeyImports: &[]KeyImport{good, test.item}})
			if r.Code != test.code || len(r.Data.KeyFiles) != 2 || r.Data.KeyFiles[1].Code != test.code || strings.Contains(r.Message, test.item.Source) {
				t.Fatalf("import = %s %s %+v", r.Code, r.Message, r.Data.KeyFiles)
			}
			if entries := must(t, s, Request{Action: "list"}).Entries; len(entries) != 1 {
				t.Fatalf("a rejected import saved %d entries", len(entries)-1)
			}
		})
	}
	limit := make([]byte, vault.MaxKeyFileSize)
	if _, err := rand.Read(limit); err != nil {
		t.Fatal(err)
	}
	if doc := importFixture(t, s, "limit.p12", limit); doc.Contents != string(limit) {
		t.Fatal("a file at the size limit changed")
	}
}

func TestKeyActionsRequireUnlockedVault(t *testing.T) {
	s := testService(t)
	key := keyfixture.Files(t)[0].Data
	importFixture(t, s, "stored.key", key)
	source := writeFixture(t, "new.key", key)
	target := filepath.Join(t.TempDir(), "out.key")
	must(t, s, Request{Action: "lock"})
	for _, r := range []Request{
		{Action: "inspect-keys", KeyImports: &[]KeyImport{{Source: source}}},
		{Action: "import-keys", KeyImports: &[]KeyImport{{Source: source, Entry: "new.key"}}},
		{Action: "export-key", Entry: "stored.key", Destination: target},
		{Action: "copy", Entry: "stored.key", Field: "raw"},
	} {
		if out := s.Execute(r); out.Code != "locked" || len(out.Data.KeyFiles) != 0 {
			t.Errorf("%s while locked = %s", r.Action, out.Code)
		}
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a locked export wrote a file")
	}
}

func TestKeyEntriesAreNotLogins(t *testing.T) {
	s := testService(t)
	var copied ClipboardWrite
	s.SetClipboard(func(write ClipboardWrite) error { copied = write; return write.Lease(func() {}) })
	pem := keyfixture.Files(t)[2].Data
	doc := importFixture(t, s, "server.pem", pem)
	if doc.Password != "" || doc.Username != "" || doc.Notes != "" || doc.Key == nil || doc.Contents != string(pem) {
		t.Fatal("key content was exposed as login fields")
	}
	for _, field := range []string{"", "password", "username", "otp"} {
		if r := s.Execute(Request{Action: "copy", Entry: "server.pem", Field: field}); r.Code != "key_entry" || copied.Text != "" {
			t.Fatalf("copy %q = %s", field, r.Code)
		}
	}
	must(t, s, Request{Action: "copy", Entry: "server.pem", Field: "raw"})
	if copied.Text != string(pem) || !copied.Sensitive || copied.Seconds == 0 {
		t.Fatal("key copy lost its contents or clipboard protection")
	}
	copied = ClipboardWrite{}
	importFixture(t, s, "bundle.p12", keyfixture.PKCS12(t))
	if r := s.Execute(Request{Action: "copy", Entry: "bundle.p12", Field: "raw"}); r.Code != "binary_entry" || copied.Text != "" {
		t.Fatalf("binary copy = %s", r.Code)
	}
	// Renaming must not turn a bare key into a password.
	bare := importFixture(t, s, "update.key", keyfixture.Files(t)[0].Data)
	rename := Request{Action: "save", Mode: "edit", Entry: "update.key", Destination: "example.com", Contents: bare.Contents, Revision: bare.Revision}
	if r := s.Execute(rename); r.Code != "key_name" {
		t.Fatalf("rename = %s", r.Code)
	}
	rename.Destination = "Archive/update.key"
	if renamed := must(t, s, rename); renamed.Contents != bare.Contents || renamed.Key == nil {
		t.Fatal("rename changed the key")
	}
}

func TestBrowserCannotDamageKeyEntries(t *testing.T) {
	s := testService(t)
	current := must(t, s, Request{Action: "status"}).VaultID
	bundle := keyfixture.PKCS12(t)
	legacy := "password\nusername: \xd5\xc5\xc8\xfd\n"
	for _, test := range []struct{ entry, raw, code string }{
		{"bundle.p12", string(bundle), "key_entry"},
		{"server.pem", string(keyfixture.Files(t)[2].Data), "key_entry"},
		{"legacy", legacy, "binary_entry"},
	} {
		saved := must(t, s, Request{Action: "save", Mode: "create", Entry: test.entry, Contents: test.raw})
		out, encoded := browserClipboardRequest(t, s, Request{Action: "fetch", VaultID: current, Entry: test.entry})
		if out.Status != "ok" || (out.Data.Key != nil) != (test.code == "key_entry") {
			t.Fatalf("%s: fetch = %s %+v", test.entry, out.Code, out.Data.Key)
		}
		if out.Data.Key != nil && (out.Data.Contents != "" || out.Data.Password != "" || bytes.Contains(encoded, []byte("PRIVATE KEY"))) {
			t.Fatalf("%s: key content was sent to the browser", test.entry)
		}
		if !bytes.Contains(encoded, []byte(`"contents":`)) {
			t.Fatal("extensions need a contents string for every fetched entry")
		}
		if out.Data.Key == nil && !out.Data.Binary {
			t.Fatal("legacy text was not marked as unsafe to edit")
		}
		for _, destination := range []string{"", "renamed"} {
			edit := Request{Action: "save", VaultID: current, Entry: test.entry, Destination: destination, Contents: out.Data.Contents + "\n", Revision: saved.Revision, Mode: "edit"}
			if edited, _ := browserClipboardRequest(t, s, edit); edited.Code != test.code {
				t.Fatalf("%s: browser edit = %s", test.entry, edited.Code)
			}
		}
		if read := must(t, s, Request{Action: "fetch", Entry: test.entry}); read.Contents != test.raw || read.Revision != saved.Revision {
			t.Fatalf("%s changed", test.entry)
		}
	}
	for _, action := range []string{"inspect-keys", "import-keys", "export-key"} {
		if out, _ := browserClipboardRequest(t, s, Request{Action: action, VaultID: current, Entry: "bundle.p12", Destination: "/x"}); out.Code != "unsupported_action" {
			t.Fatalf("browser %s = %s", action, out.Code)
		}
	}
	if out, _ := browserClipboardRequest(t, s, Request{Action: "list", KeyImports: &[]KeyImport{}}); out.Code != "invalid_request" {
		t.Fatalf("browser key imports = %s", out.Code)
	}
}

func TestKeyEntryName(t *testing.T) {
	bare := string(keyfixture.Files(t)[0].Data)
	for _, test := range []struct{ source, raw, want string }{
		{"/x/update_private", bare, "update_private.key"},
		{"/x/update_public", bare, "update_public.pub"},
		{"/x/.hidden:key. ", "", "hidden-key"},
		{"/x/id_ed25519", "", "id_ed25519"},
		{"/x/...", "", "key"},
	} {
		if got := KeyEntryName(test.source, test.raw); got != test.want || vault.ValidatePath(got) != nil {
			t.Errorf("KeyEntryName(%q) = %q, want %q", test.source, got, test.want)
		}
	}
}

func TestKeyActivityOmitsNames(t *testing.T) {
	s := testService(t)
	importFixture(t, s, "server.pem", keyfixture.Files(t)[2].Data)
	target := filepath.Join(t.TempDir(), "server.pem")
	must(t, s, Request{Action: "export-key", Entry: "server.pem", Destination: target})
	seen := map[string]bool{}
	for _, item := range must(t, s, Request{Action: "activity"}).Activity {
		seen[item.Action] = true
	}
	if !seen["import-keys"] || !seen["export-key"] || seen["inspect-keys"] {
		t.Fatalf("activity = %v", seen)
	}
}
