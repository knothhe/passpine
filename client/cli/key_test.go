package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/knothhe/passpine/client/internal/keyfixture"
	"github.com/knothhe/passpine/client/vault"
)

// roundTripKeys runs both directions with files and with pipes.
func roundTripKeys(t *testing.T, run func(input string, args ...string) string) {
	t.Helper()
	sources, exports := t.TempDir(), t.TempDir()
	for _, file := range keyfixture.Files(t) {
		source := filepath.Join(sources, file.Name)
		if err := os.WriteFile(source, file.Data, 0o644); err != nil {
			t.Fatal(err)
		}
		run("", "key", "import", source, "files/")
		run(string(file.Data), "key", "import", "-", "piped/"+file.Name)
		target := filepath.Join(exports, file.Name)
		run("", "key", "export", "files/"+file.Name, exports)
		if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, file.Data) {
			t.Fatalf("%s: exported file differs: %v", file.Name, err)
		}
		if info, err := os.Stat(target); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: mode %v %v", file.Name, info.Mode(), err)
		}
		if got := run("", "show", "piped/"+file.Name); got != string(file.Data) {
			t.Fatalf("%s: show differs", file.Name)
		}
		// insert -m stays a byte-exact way to add the same content.
		run(string(file.Data), "insert", "-m", "inserted/"+file.Name)
		if got := run("", "show", "inserted/"+file.Name); got != string(file.Data) {
			t.Fatalf("%s: insert -m changed the content", file.Name)
		}
		if got, err := os.ReadFile(source); err != nil || !bytes.Equal(got, file.Data) {
			t.Fatalf("%s: source changed: %v", file.Name, err)
		}
	}
}

func TestKeyFilesRoundTrip(t *testing.T) {
	h := newHarness(t)
	roundTripKeys(t, func(input string, args ...string) string {
		c := h.command(input)
		defer c.close()
		store, err := c.open()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Vault.Unlock(testPassphrase); err != nil {
			t.Fatal(err)
		}
		if err := commands[args[0]](c, args[1:]); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return c.stdout.(*bytes.Buffer).String()
	})
}

func TestKeyFilesRoundTripThroughDesktop(t *testing.T) {
	h := newHarness(t)
	openDesktopHarness(t, h)
	roundTripKeys(t, func(input string, args ...string) string { return runDesktopCommand(t, h, input, args...) })
}

func TestKeyCommandsRefuseUnsafeRequests(t *testing.T) {
	h := newHarness(t)
	directory := t.TempDir()
	write := func(name string, data []byte) string {
		file := filepath.Join(directory, name)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	files := keyfixture.Files(t)
	bare, pem := files[0].Data, files[2].Data
	source := write("update", bare)
	fails := func(want, input string, args ...string) {
		t.Helper()
		out, err := h.run(input, args...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if strings.Contains(err.Error()+out, string(bare)) {
			t.Fatal("key content appeared in the output")
		}
	}
	fails("must end in .key", "", "key", "import", source, "app/update")
	fails("full entry name", string(bare), "key", "import", "-")
	fails("full entry name", string(bare), "key", "import", "-", "app/")
	fails("No key or certificate", "hello\n", "key", "import", "-", "note")
	fails("Could not read", "", "key", "import", filepath.Join(directory, "missing"), "x.key")
	fails("Could not read", "", "key", "import", directory, "x.key")
	fails("4 MiB limit", "", "key", "import", write("large.p12", make([]byte, vault.MaxKeyFileSize+1)))
	fails("4 MiB limit", strings.Repeat("x", vault.MaxKeyFileSize+1), "key", "import", "-", "large.p12")

	if out := h.must("", "key", "import", source); !strings.Contains(out, "Imported update.key (44 bytes)") || !strings.Contains(out, "no passphrase") {
		t.Fatalf("import = %q", out)
	}
	fails("already exists", string(pem), "key", "import", "-", "update.key")
	if h.must("", "show", "update.key") != string(bare) {
		t.Fatal("a refused import replaced the key")
	}
	h.must(string(pem), "key", "import", "-f", "-", "update.key")
	if h.must("", "show", "update.key") != string(pem) {
		t.Fatal("import -f did not replace the key")
	}

	target := write("existing", []byte("keep"))
	fails("already exists", "", "key", "export", "update.key", target)
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatal("export replaced a file")
	}
	h.must("", "key", "export", "-f", "update.key", target)
	if got, _ := os.ReadFile(target); !bytes.Equal(got, pem) {
		t.Fatal("export -f did not replace the file")
	}
	if out := h.must("", "key", "export", "update.key", "-"); out != string(pem) {
		t.Fatal("export to standard output differs")
	}
	fails("does not exist", "", "key", "export", "update.key", filepath.Join(directory, "missing")+"/")
	fails("Could not write", "", "key", "export", "update.key", filepath.Join(directory, "missing", "x"))
	fails("not in the password store", "", "key", "export", "missing.key", directory)
	h.must("pw\n", "insert", "-e", "login")
	fails("not a key file entry", "", "key", "export", "login", directory)

	fails("no password to replace", "", "generate", "-i", "update.key")
	h.must(string(keyfixture.PKCS12(t)), "key", "import", "-", "bundle.p12")
	h.editor = "unused-editor"
	fails("binary data", "", "edit", "bundle.p12")
}

func TestKeyCommandKeepsEntriesNamedKey(t *testing.T) {
	h := newHarness(t)
	if _, err := h.run("", "key"); err == nil || !strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("key without arguments = %v", err)
	}
	h.must("pw\n", "insert", "-e", "key")
	if out := h.must("", "key"); out != "pw\n" {
		t.Fatalf("entry named key = %q", out)
	}
}

func TestInsertRejectsOversizedInput(t *testing.T) {
	h := newHarness(t)
	limit := strings.Repeat("x", vault.MaxEntrySize)
	h.must(limit, "insert", "-m", "limit")
	if out := h.must("", "show", "limit"); out != limit {
		t.Fatal("content at the limit changed")
	}
	if _, err := h.run(limit+"y", "insert", "-m", "over"); err == nil {
		t.Fatal("oversized content was accepted")
	} else if message := h.command("").describe(err); !strings.Contains(message, "8 MiB limit") {
		t.Fatalf("message = %q", message)
	}
	if _, err := h.run("", "show", "over"); err == nil {
		t.Fatal("oversized content was truncated and saved")
	}
	if _, err := h.run(limit+"y", "insert", "-m", "-f", "limit"); err == nil {
		t.Fatal("oversized replacement was accepted")
	}
	if out := h.must("", "show", "limit"); out != limit {
		t.Fatal("a rejected replacement changed the entry")
	}
}

func TestKeyImportCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := newHarness(t)
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "T"}} {
		if out, err := exec.Command("git", append([]string{"-C", h.store}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	h.must(string(keyfixture.PKCS12(t)), "key", "import", "-", "bundle.p12")
	out, err := exec.Command("git", "-C", h.store, "log", "--format=%s").Output()
	if err != nil || strings.TrimSpace(string(out)) != "Import key file bundle.p12 to store." {
		t.Fatalf("git log = %q, %v", out, err)
	}
}
