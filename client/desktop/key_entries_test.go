package desktop

import (
	"bytes"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/knothhe/passpine/client/app"
	"github.com/knothhe/passpine/client/internal/keyfixture"
)

// keyEntriesFixture uses a real preview vault with fictional entries. drain
// applies main-thread callbacks until the service is idle.
func keyEntriesFixture(t *testing.T, language string) (*application, *app.Service, func()) {
	t.Helper()
	service, err := app.New(app.Options{DataDir: t.TempDir(), Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	a := newApplication(service)
	a.state = service.Execute(app.Request{Action: "unlock", Passphrase: app.DemoPassphrase}).Data
	if a.state.Locked {
		t.Fatal("preview vault is locked")
	}
	a.state.Settings.Language, a.settings.Language = language, language
	callbacks := make(chan func(), 16)
	a.runOnMain = func(callback func()) { callbacks <- callback }
	service.SetClipboard(func(write app.ClipboardWrite) error {
		return write.Lease(func() { a.clipboard = write.Text })
	})
	drain := func() {
		t.Helper()
		awaitMain(t, callbacks)
		for a.busy || len(callbacks) != 0 {
			awaitMain(t, callbacks)
			a.state.Settings.Language = language
		}
	}
	return a, service, drain
}

func writeKeyFixtures(t *testing.T) (string, map[string][]byte) {
	t.Helper()
	directory, contents := t.TempDir(), map[string][]byte{}
	for _, file := range keyfixture.Files(t) {
		contents[file.Name] = file.Data
		if err := os.WriteFile(filepath.Join(directory, file.Name), file.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory, contents
}

func chooseKeyFiles(a *application, paths ...string) {
	a.preferences.openDialog = func(options mygo.OpenDialogOptions) ([]string, error) {
		if !options.Multiple || !options.ShowHiddenFiles {
			return nil, errors.New("key files need a multiple selection including hidden folders")
		}
		return paths, nil
	}
}

func TestKeyFilesImportViewCopyAndExport(t *testing.T) {
	a, service, drain := keyEntriesFixture(t, "zh-CN")
	directory, contents := writeKeyFixtures(t)
	chooseKeyFiles(a, filepath.Join(directory, "id_ed25519"), filepath.Join(directory, "id_ed25519.pub"), filepath.Join(directory, "signing.p12"))
	view := ui.NewTester(testView(a), 1120, 760)
	view.SetPreferences(ui.Preferences{ReduceMotion: true})
	if err := view.Click("导入密钥文件"); err != nil {
		t.Fatal(err)
	}
	drain()
	view.Frame()
	if !a.keys.review.open || len(a.keys.review.rows) != 3 || !view.HasText("部分私钥没有口令保护。可以正常导入，但导出后的文件任何人都能直接使用。") {
		t.Fatalf("review did not open: %+v %s", a.keys, a.errorText)
	}
	if err := view.Click("导入 3 个文件"); err != nil {
		t.Fatal(err)
	}
	drain()
	view.Frame()
	if a.keys.review.open || a.detail.Entry != "id_ed25519" || a.detail.Key == nil {
		t.Fatalf("import did not open the first entry: %s", a.errorText)
	}
	private := string(contents["id_ed25519"])
	line := strings.Split(private, "\n")[1]
	if view.HasText(line) || view.HasText("显示或隐藏密码") || view.HasText("复制密码 id_ed25519") {
		t.Fatal("private key was visible or presented as a login")
	}
	if err := view.Click("显示私钥内容"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText(strings.TrimRight(private, "\n")) {
		t.Fatal("explicit reveal did not show the key")
	}
	if err := view.Click("复制内容"); err != nil {
		t.Fatal(err)
	}
	drain()
	if a.clipboard != private {
		t.Fatal("copied key differs from the file")
	}
	view.Frame()
	if err := view.Click("打开配对条目 id_ed25519.pub"); err != nil {
		t.Fatal(err)
	}
	drain()
	view.Frame()
	if a.detail.Entry != "id_ed25519.pub" || !view.HasText(strings.TrimSpace(string(contents["id_ed25519.pub"]))) {
		t.Fatal("public key is not shown directly")
	}

	a.selectEntry("signing.p12")
	drain()
	view.Frame()
	if !view.HasText("二进制内容不能显示或复制，请导出为文件。") || view.HasText("复制内容") {
		t.Fatal("binary key offers text actions")
	}
	target := filepath.Join(t.TempDir(), "signing.p12")
	a.preferences.saveDialog = func(options mygo.SaveDialogOptions) (string, error) {
		if options.DefaultPath != "signing.p12" {
			return "", errors.New("unexpected default name")
		}
		return target, nil
	}
	export := func() {
		t.Helper()
		if err := view.Click("导出为文件…"); err != nil {
			t.Fatal(err)
		}
		drain()
	}
	export()
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, contents["signing.p12"]) {
		t.Fatalf("exported file differs: %v %s", err, a.errorText)
	}
	if info, _ := os.Stat(target); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("exported mode = %v", info.Mode())
	}
	view.Frame()
	export()
	if a.errorText != "目标位置已有同名文件，未覆盖" {
		t.Fatalf("second export = %q", a.errorText)
	}
	for name := range contents {
		if source, err := os.ReadFile(filepath.Join(directory, name)); err != nil || !bytes.Equal(source, contents[name]) {
			t.Fatalf("%s: source file changed", name)
		}
	}
	if doc := service.Execute(app.Request{Action: "fetch", Entry: "signing.p12"}); doc.Data.Contents != string(contents["signing.p12"]) {
		t.Fatal("stored content changed")
	}
}

func TestKeyImportReviewExplainsProblems(t *testing.T) {
	a, _, drain := keyEntriesFixture(t, "zh-CN")
	directory, contents := writeKeyFixtures(t)
	notes := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	chooseKeyFiles(a, notes, filepath.Join(directory, "update.key"))
	view := ui.NewTester(testView(a), 1120, 760)
	view.SetPreferences(ui.Preferences{ReduceMotion: true})
	a.importKeyFiles()
	drain()
	view.Frame()
	if !view.HasText("未识别出密钥或证书内容，不会导入。") || !view.HasText("导入 1 个文件") {
		t.Fatal("unrecognized file was not explained")
	}
	row := a.keys.review.rows[1]
	row.name = a.state.Entries[0].Path
	view.Frame()
	if !view.HasText("密码库中已有同名条目，请更改名称。") {
		t.Fatal("existing name was not reported")
	}
	// The service rejects a name that would turn the key into a password.
	row.name = "example"
	a.submitKeyImport()
	drain()
	view.Frame()
	if !a.keys.review.open || row.code != "key_name" || !view.HasText("单行密钥的名称需要以 .key 或 .pub 等扩展名结尾，否则会被当作登录密码。") {
		t.Fatalf("name problem was not explained: %q %q", row.code, a.errorText)
	}
	row.name, row.code = "keys/update.key", ""
	a.submitKeyImport()
	drain()
	if a.keys.review.open || a.detail.Entry != "keys/update.key" || a.detail.Contents != string(contents["update.key"]) {
		t.Fatalf("corrected import failed: %s", a.errorText)
	}
}

func TestLockCancelsKeyFileWork(t *testing.T) {
	a, _, drain := keyEntriesFixture(t, "en")
	directory, _ := writeKeyFixtures(t)
	source := filepath.Join(directory, "server.pem")
	chosen := make(chan struct{})
	a.preferences.openDialog = func(mygo.OpenDialogOptions) ([]string, error) { <-chosen; return []string{source}, nil }
	a.importKeyFiles()
	a.lock()
	close(chosen)
	drain()
	if a.keys.picking != nil || a.keys.review.open || a.busy {
		t.Fatal("a file chosen before the lock was still processed")
	}
	a.state.Locked = false
	a.keys.review = keyImportReview{open: true, rows: []*keyImportRow{{file: app.KeyFile{Source: source}, name: "x"}}}
	a.keys.export = &keyEntryExport{current: a.keySession(), entry: "x", destination: filepath.Join(t.TempDir(), "x")}
	a.clearSecrets()
	if a.keys.review.open || a.keys.export != nil {
		t.Fatal("lock kept key file state")
	}
}

func TestKeyEntryEditOnlyRenames(t *testing.T) {
	a, service, drain := keyEntriesFixture(t, "zh-CN")
	bundle := string(keyfixture.PKCS12(t))
	service.Execute(app.Request{Action: "save", Mode: "create", Entry: "bundle.p12", Contents: bundle})
	a.queueMetadataRefresh(true)
	drain()
	a.selectEntry("bundle.p12")
	drain()
	a.editEntry()
	view := ui.NewTester(testView(a), 1120, 760)
	if !view.HasText("重命名或移动") || view.HasText("原文模式") || view.HasText("保存草稿") || view.HasText("生成并填入密码") {
		t.Fatal("key entry offers text editing")
	}
	a.editor.setPath("归档", "bundle.p12")
	a.saveDraft()
	if a.busy {
		t.Fatal("renaming a key saved its content as a draft")
	}
	a.saveEntry()
	drain()
	if a.detail.Entry != "归档/bundle.p12" || a.detail.Contents != bundle {
		t.Fatalf("rename changed the content: %s", a.errorText)
	}
}

func TestQuickSearchOpensKeyEntriesInsteadOfCopying(t *testing.T) {
	a, _ := quickSearchFixture()
	a.quick.results = []app.Entry{{Path: "id_ed25519", Name: "id_ed25519", Key: true}}
	a.state.Entries = a.quick.results
	a.service = backendFunc(func(request app.Request) app.Response {
		if request.Action == "copy" {
			t.Error("a key file was copied as a password")
		}
		return app.Response{Status: "ok", Data: a.state}
	})
	a.quick.visible, a.quick.selected = true, 0
	a.copyQuickSearchResult()
	if a.selected != "id_ed25519" {
		t.Fatalf("quick search did not open the key: %q", a.selected)
	}
}

// Renders every key surface in both languages. Set PASSPINE_KEY_SCREENSHOTS to
// keep the images for review.
func TestKeyEntryLayouts(t *testing.T) {
	directory, contents := writeKeyFixtures(t)
	output := os.Getenv("PASSPINE_KEY_SCREENSHOTS")
	for _, language := range []string{"zh-CN", "en"} {
		a, service, drain := keyEntriesFixture(t, language)
		for _, name := range []string{"id_ed25519", "id_ed25519.pub", "signing.p12", "site.crt"} {
			if r := service.Execute(app.Request{Action: "save", Mode: "create", Entry: "Keys/" + name, Contents: string(contents[name])}); r.Status != "ok" {
				t.Fatal(r.Message)
			}
		}
		a.queueMetadataRefresh(true)
		drain()
		a.filter = "folder:Keys"
		notes := filepath.Join(directory, "readme.txt")
		if err := os.WriteFile(notes, []byte("not a key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		chooseKeyFiles(a, filepath.Join(directory, "update.key"), filepath.Join(directory, "update.pub"), filepath.Join(directory, "signing.p12"), notes)
		for _, size := range [][2]int{{1120, 760}, {860, 620}} {
			for _, dark := range []bool{false, true} {
				view := ui.NewTester(testView(a), size[0], size[1])
				view.SetPreferences(ui.Preferences{ReduceMotion: true})
				view.SetDark(dark)
				capture := func(name string, labels ...string) {
					t.Helper()
					view.Advance(time.Second)
					view.Frame()
					for _, label := range labels {
						if !view.HasText(label) {
							t.Errorf("%s %s %v: missing %q", language, name, size, label)
						}
					}
					assertTypographyBounds(t, view, size[0], size[1], labels...)
					if output == "" {
						return
					}
					theme := "light"
					if dark {
						theme = "dark"
					}
					file, err := os.Create(filepath.Join(output, strings.Join([]string{language, name, theme, map[int]string{1120: "wide", 860: "narrow"}[size[0]]}, "-")+".png"))
					if err != nil {
						t.Fatal(err)
					}
					defer file.Close()
					if err := png.Encode(file, view.Image()); err != nil {
						t.Fatal(err)
					}
				}
				for _, name := range []string{"id_ed25519", "id_ed25519.pub", "signing.p12", "site.crt"} {
					a.selectEntry("Keys/" + name)
					if a.busy {
						drain()
					}
					capture(name, a.t("导出为文件…"), a.t("文件内容"), a.t("格式"))
				}
				a.editEntry()
				capture("rename", a.t("重命名或移动"), a.t("保存"))
				a.closeEditor()
				a.importKeyFiles()
				drain()
				// A new surface includes the open dialog in its first image.
				view = ui.NewTester(testView(a), size[0], size[1])
				view.SetPreferences(ui.Preferences{ReduceMotion: true})
				view.SetDark(dark)
				capture("import", a.t("每个文件原样加密为一个条目，原文件不会被修改或删除。"), a.t("导入 %d 个文件", 3))
				a.keys.review = keyImportReview{}
			}
		}
	}
}
