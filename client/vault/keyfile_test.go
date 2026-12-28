package vault

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/knothhe/passpine/client/internal/keyfixture"
)

func TestKeyFilesSurviveSaveMoveAndTrash(t *testing.T) {
	v := newFixture(t)
	for _, file := range keyfixture.Files(t) {
		t.Run(file.Name, func(t *testing.T) {
			raw := string(file.Data)
			doc := mustSave(t, v, "Keys/"+file.Name, raw, "")
			if doc.Key == nil || string(doc.Key.Role) != file.Role || doc.Key.Size != len(raw) {
				t.Fatalf("classification = %+v, want %s", doc.Key, file.Role)
			}
			if doc.Password != "" || doc.Username != "" || doc.Notes != "" || len(doc.Fields) != 0 {
				t.Fatal("key content was parsed as a login")
			}
			if err := v.Move("Keys/"+file.Name, "Moved/"+file.Name, doc.Revision); err != nil {
				t.Fatal(err)
			}
			read, err := v.Read("Moved/" + file.Name)
			if err != nil || read.Raw != raw {
				t.Fatalf("content changed after move: %v", err)
			}
			record, err := v.Trash("Moved/"+file.Name, read.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if stored, err := v.ReadRecovery(record.ID); err != nil || stored.Raw != raw {
				t.Fatalf("recovery record changed the content: %v", err)
			}
			if restored, err := v.Restore(record.ID, "Keys/"+file.Name); err != nil || restored.Raw != raw {
				t.Fatalf("restore changed the content: %v", err)
			}
			if read, err = v.Read("Keys/" + file.Name); err != nil || read.Raw != raw {
				t.Fatalf("restored entry differs: %v", err)
			}
		})
	}
}

func TestLargestKeyFileFitsRecovery(t *testing.T) {
	v := newFixture(t)
	raw := make([]byte, MaxKeyFileSize)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	doc := mustSave(t, v, "large.p12", string(raw), "")
	record, err := v.Trash("large.p12", doc.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if restored, err := v.Restore(record.ID, "large.p12"); err != nil || restored.Raw != string(raw) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := v.Save("over", strings.Repeat("x", maxPlaintextSize+1), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized entry error = %v", err)
	}
	if _, err := v.Read("over"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized entry was partly saved: %v", err)
	}
}

func TestTextRecoveryFormatIsUnchanged(t *testing.T) {
	v := newFixture(t)
	keys, _, err := v.token()
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := v.encryptRecord(RecoveryRecord{ID: randomID(), Kind: "trash", Path: "login", Raw: "pw\n"}, keys)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := decrypt(encrypted, keys)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(plain, &record); err != nil || record["raw"] != "pw\n" {
		t.Fatalf("record = %v, %v", record, err)
	}
	if _, ok := record["binary"]; ok {
		t.Fatal("text records gained a binary field")
	}
}

func TestClassifyKeyLeavesLoginsAlone(t *testing.T) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	password := base64.StdEncoding.EncodeToString(random)
	for _, test := range []struct{ name, raw string }{
		{"example.com", "secret\nusername: alex\n"},
		{"example.com", ""},
		{"example.com", "secret\nid: |\n-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"},
		{"api.example.com", "sk-proj-abcdefghijklmnopqrstuvwxyz0123456789abcdefghijkl"},
		{"api.example.com", "ssh-rsa is not my password"},
		// A generated Base64 password without a key file name.
		{"example.com", password},
		{"example.com", hex.EncodeToString(random)},
		// The export password of a bundle stored next to it.
		{"signing.p12", "correct horse battery staple"},
		{"server.key", password + "\nusername: alex\n"},
		{"example.com", "\xc3\xdc\xc2\xeb\nusername: \xd5\xc5\xc8\xfd\n"},
	} {
		if info := ClassifyKey(test.name, test.raw); info != nil {
			t.Errorf("%s was classified as %+v", test.name, info)
		}
	}
	if IsText("\xc3\xdc\xc2\xeb") {
		t.Error("legacy encoded text was reported as safe to edit")
	}
}

func TestClassifyKeyFormats(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	entity, err := openpgp.NewEntity("Fixture", "", "fixture@example.invalid", cryptoConfig())
	if err != nil {
		t.Fatal(err)
	}
	pgp := func(kind string, write func(*bytes.Buffer) error) string {
		var body, out bytes.Buffer
		if err := write(&body); err != nil {
			t.Fatal(err)
		}
		w, err := armor.Encode(&out, kind, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(body.Bytes())
		_ = w.Close()
		return out.String()
	}
	pgpPrivate := pgp(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return entity.SerializePrivate(b, cryptoConfig()) })
	pgpPublic := pgp(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return entity.Serialize(b) })
	minisign := func(size int, kdf string) string {
		data := make([]byte, size)
		copy(data, "Ed"+kdf)
		return "untrusted comment: fixture\n" + base64.StdEncoding.EncodeToString(data) + "\n"
	}
	for _, test := range []struct {
		name, raw  string
		role       KeyRole
		format     string
		protection KeyProtection
	}{
		{"seed.key", base64.StdEncoding.EncodeToString(private.Seed()), KeyPrivate, "Base64", KeyUnprotected},
		{"seed.key", base64.RawStdEncoding.EncodeToString(private), KeyPrivate, "Base64", KeyUnprotected},
		{"seed.key", hex.EncodeToString(private.Seed()) + "\n", KeyPrivate, "Hex", KeyUnprotected},
		{"seed.pub", base64.StdEncoding.EncodeToString(public), KeyPublic, "Base64", KeyProtectionUnknown},
		{"any", "PuTTY-User-Key-File-3: ssh-ed25519\r\nEncryption: aes256-cbc\r\nComment: x\r\n", KeyPrivate, "PuTTY", KeyEncrypted},
		{"any", "PuTTY-User-Key-File-2: ssh-rsa\nEncryption: none\n", KeyPrivate, "PuTTY", KeyUnprotected},
		{"any", "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\nAAAA\n-----END RSA PRIVATE KEY-----\n", KeyPrivate, "PEM", KeyEncrypted},
		{"any", "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n", KeyPrivate, "PEM", KeyEncrypted},
		// A damaged private key is still a private key.
		{"any", "-----BEGIN PRIVATE KEY-----\n???", KeyPrivate, "PEM", KeyProtectionUnknown},
		{"any", minisign(158, "Sc"), KeyPrivate, "minisign", KeyEncrypted},
		{"any", minisign(158, "\x00\x00"), KeyPrivate, "minisign", KeyUnprotected},
		{"any", minisign(42, ""), KeyPublic, "minisign", KeyProtectionUnknown},
		{"any.key", base64.StdEncoding.EncodeToString([]byte(minisign(158, "Sc"))), KeyPrivate, "minisign", KeyEncrypted},
		{"any", "AGE-SECRET-KEY-1FIXTURE\n", KeyPrivate, "age", KeyUnprotected},
		{"any", pgpPrivate, KeyPrivate, "OpenPGP", KeyUnprotected},
		{"any", pgpPublic, KeyPublic, "OpenPGP", KeyProtectionUnknown},
		{"any", "\x00\x01\x02", KeyOther, "", KeyProtectionUnknown},
		{"any.p12", "\xff\xfe\xfd", KeyOther, "", KeyProtectionUnknown},
	} {
		info := ClassifyKey(test.name, test.raw)
		if info == nil || info.Role != test.role || info.Format != test.format || info.Protection != test.protection {
			t.Errorf("%s %s: got %+v", test.name, test.format, info)
		}
	}
	files := map[string]*KeyInfo{}
	for _, file := range keyfixture.Files(t) {
		files[file.Name] = ClassifyKey("any", string(file.Data))
	}
	open, locked, sshPublic := files["id_ed25519"], files["id_ed25519_locked"], files["id_ed25519.pub"]
	if open.Protection != KeyUnprotected || locked.Protection != KeyEncrypted || open.Algorithm != "Ed25519" {
		t.Fatalf("OpenSSH protection: %+v %+v", open, locked)
	}
	if sshPublic.Fingerprint == "" || open.Fingerprint != sshPublic.Fingerprint || locked.Fingerprint != sshPublic.Fingerprint {
		t.Fatal("OpenSSH private and public files have different fingerprints")
	}
	if files["site.crt"].Algorithm != "ECDSA P-256" || files["signing.p12"].Format != "PKCS#12" {
		t.Fatalf("certificate descriptions: %+v %+v", files["site.crt"], files["signing.p12"])
	}
}

func TestKeyNameHints(t *testing.T) {
	paths := []string{"ssh/id_ed25519", "ssh/id_ed25519.pub", "ssh/deploy", "ssh/deploy.pub", "example.pub", "github.com/key.pub", "apple/sign.P12", "example.com", "id_card", "app/update.key", "app/update.pub"}
	hints := KeyNameHints(paths)
	for _, name := range paths {
		want := name != "example.pub" && name != "example.com" && name != "id_card"
		if hints[name] != want {
			t.Errorf("hint for %s = %v, want %v", name, hints[name], want)
		}
	}
	exists := func(name string) bool { return slices.Contains(paths, name) }
	for name, want := range map[string]string{
		"ssh/deploy": "ssh/deploy.pub", "ssh/deploy.pub": "ssh/deploy", "app/update.key": "app/update.pub", "app/update.pub": "app/update.key", "example.pub": "", "example.com": "",
	} {
		if got := RelatedKey(name, exists); got != want {
			t.Errorf("RelatedKey(%s) = %q, want %q", name, got, want)
		}
	}
}

// OpenSSL output covers real bundles where the tool is installed.
func TestOpenSSLBundleRoundTrip(t *testing.T) {
	tool, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("OpenSSL is not installed")
	}
	directory := t.TempDir()
	write := func(name string, data []byte) string {
		file := filepath.Join(directory, name)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	run := func(args ...string) {
		if out, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
			t.Skipf("OpenSSL cannot create the fixture: %v: %s", err, out)
		}
	}
	config := write("openssl.cnf", []byte("[req]\ndistinguished_name=dn\n[dn]\n"))
	key, certificate, bundle := filepath.Join(directory, "key.pem"), filepath.Join(directory, "cert.pem"), filepath.Join(directory, "bundle.p12")
	run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-config", config, "-subj", "/CN=Fixture", "-keyout", key, "-out", certificate)
	run("pkcs12", "-export", "-inkey", key, "-in", certificate, "-passout", "pass:fixture", "-out", bundle)
	raw, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	v := newFixture(t)
	doc := mustSave(t, v, "bundle", string(raw), "")
	if doc.Key == nil || doc.Key.Format != "PKCS#12" || doc.Key.Role != KeyBundle {
		t.Fatalf("bundle = %+v", doc.Key)
	}
	read, err := v.Read("bundle")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal([]byte(read.Raw), raw) {
		t.Fatal("bundle changed")
	}
	out := write("restored.p12", []byte(read.Raw))
	if output, err := exec.Command(tool, "pkcs12", "-in", out, "-passin", "pass:fixture", "-nodes").CombinedOutput(); err != nil {
		t.Fatalf("restored bundle is unusable: %v: %s", err, output)
	}
}
