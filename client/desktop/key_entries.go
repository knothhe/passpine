package desktop

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/knothhe/passpine/client/app"
	"github.com/knothhe/passpine/client/vault"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// Longer text stays exportable and copyable but is not laid out on screen.
const maxShownKeyText = 64 << 10

// keyEntriesState holds key file import and export. File panels outlive the
// click that opened them, so each result is checked against its own session.
type keyEntriesState struct {
	picking *keyFilePick
	export  *keyEntryExport
	review  keyImportReview
}

type keyFilePick struct {
	current func() bool
	folder  string
	paths   []string
}

type keyEntryExport struct {
	current                      func() bool
	entry, revision, destination string
}

type keyImportReview struct {
	open bool
	rows []*keyImportRow
}

type keyImportRow struct {
	file app.KeyFile
	name string
	code string
}

// keySession expires with the unlocked session or the vault.
func (a *application) keySession() func() bool {
	generation, vaultID := a.generation, a.state.VaultID
	return func() bool {
		return !a.closing && !a.state.Locked && a.generation == generation && a.state.VaultID == vaultID
	}
}

// isKeyEntry uses the decrypted entry when it is open and the name otherwise.
func (a *application) isKeyEntry(entry app.Entry) bool {
	if !a.state.Locked && a.detail.Entry == entry.Path {
		return a.detail.Key != nil
	}
	return entry.Key
}

func (a *application) importKeyFiles() {
	if a.closing || a.updates.preparing || a.keys.picking != nil || a.keys.review.open {
		return
	}
	if a.editor.open {
		a.requestEditorClose(a.importKeyFiles)
		return
	}
	if !a.state.Configured {
		a.openSetup()
		return
	}
	a.exitBatch()
	if a.page != "entries" || a.setup {
		a.navigate("entries", "")
	}
	a.show()
	if a.state.Locked {
		a.beginUnlock("import-keys")
		return
	}
	pick := &keyFilePick{current: a.keySession()}
	if folder, ok := strings.CutPrefix(a.filter, "folder:"); ok {
		pick.folder = folder
	}
	a.keys.picking = pick
	open := a.preferences.openDialog
	if open == nil {
		open = mygo.Dialog.Open
	}
	// Keys commonly live in hidden folders such as .ssh.
	options := mygo.OpenDialogOptions{Parent: a.dialogParent(), Title: a.t("选择要导入的密钥或证书文件"), ButtonLabel: a.t("选择"), Multiple: true, ShowHiddenFiles: true}
	go func() {
		paths, err := open(options)
		a.runOnMain(func() {
			if a.keys.picking != pick {
				return
			}
			if !pick.current() || err != nil || len(paths) == 0 {
				a.keys.picking = nil
				if err != nil && pick.current() {
					a.errorText = err.Error()
				}
				a.invalidate()
				return
			}
			pick.paths = paths
			a.flushKeyEntries()
			a.invalidate()
		})
	}()
}

func (a *application) exportKeyEntry() {
	if a.closing || a.updates.preparing || a.keys.export != nil || a.state.Locked || a.detail.Entry == "" || a.detail.Key == nil {
		return
	}
	export := &keyEntryExport{current: a.keySession(), entry: a.detail.Entry, revision: a.detail.Revision}
	a.keys.export = export
	save := a.preferences.saveDialog
	if save == nil {
		save = mygo.Dialog.Save
	}
	options := mygo.SaveDialogOptions{Parent: a.dialogParent(), Title: a.t("导出密钥文件"), DefaultPath: entryName(export.entry), CreateDirectories: true}
	go func() {
		destination, err := save(options)
		a.runOnMain(func() {
			if a.keys.export != export {
				return
			}
			if !export.current() || err != nil || destination == "" {
				a.keys.export = nil
				if err != nil && export.current() {
					a.errorText = err.Error()
				}
				a.invalidate()
				return
			}
			export.destination = destination
			a.flushKeyEntries()
			a.invalidate()
		})
	}()
}

// flushKeyEntries starts chosen work once the service is idle. Closing a native
// panel refocuses the window, which may already have started a refresh.
func (a *application) flushKeyEntries() {
	if a.busy || a.closing {
		return
	}
	if pick := a.keys.picking; pick != nil && pick.paths != nil {
		a.keys.picking = nil
		if pick.current() {
			selected := make([]app.KeyImport, len(pick.paths))
			for i, file := range pick.paths {
				selected[i].Source = file
			}
			a.call(app.Request{Action: "inspect-keys", VaultID: a.state.VaultID, Destination: pick.folder, KeyImports: &selected}, func(d app.Data) {
				if pick.current() {
					a.reviewKeyFiles(d.KeyFiles)
				}
			})
		}
		return
	}
	if export := a.keys.export; export != nil && export.destination != "" {
		a.keys.export = nil
		if export.current() {
			a.call(app.Request{Action: "export-key", VaultID: a.state.VaultID, Entry: export.entry, Revision: export.revision, Destination: export.destination}, func(app.Data) {
				a.notice = a.t("密钥文件已导出，仅当前用户可读取")
			})
		}
	}
}

func (a *application) reviewKeyFiles(files []app.KeyFile) {
	a.keys.review = keyImportReview{open: true}
	for _, file := range files {
		a.keys.review.rows = append(a.keys.review.rows, &keyImportRow{file: file, name: file.Entry, code: file.Code})
	}
}

// problem explains why a row cannot be imported under its current name.
func (a *application) keyImportProblem(row *keyImportRow) string {
	if row.file.Key == nil {
		return a.keyFileMessage(row.file.Code)
	}
	name := strings.TrimSpace(row.name)
	if vault.ValidatePath(name) != nil {
		return a.t("名称无效，请使用 path/to/entry 这样的名称。")
	}
	for _, other := range a.keys.review.rows {
		if other != row && other.file.Key != nil && strings.EqualFold(strings.TrimSpace(other.name), name) {
			return a.t("名称与另一个文件重复。")
		}
	}
	for _, entry := range a.state.Entries {
		if strings.EqualFold(entry.Path, name) {
			return a.t("密码库中已有同名条目，请更改名称。")
		}
	}
	return a.keyFileMessage(row.code)
}

func (a *application) keyFileMessage(code string) string {
	switch code {
	case "":
		return ""
	case "not_key":
		return a.t("未识别出密钥或证书内容，不会导入。")
	case "too_large":
		return a.t("文件超过 4 MiB，不会导入。")
	case "key_name":
		return a.t("单行密钥的名称需要以 .key 或 .pub 等扩展名结尾，否则会被当作登录密码。")
	case "already_exists":
		return a.t("密码库中已有同名条目，请更改名称。")
	case "invalid_path":
		return a.t("名称无效，请使用 path/to/entry 这样的名称。")
	case "unreadable":
		return a.t("无法读取所选文件，请检查文件和访问权限")
	}
	return a.t("未能保存此文件，请重试。")
}

func (a *application) submitKeyImport() {
	if a.busy || !a.keys.review.open {
		return
	}
	selected := []app.KeyImport{}
	for _, row := range a.keys.review.rows {
		if row.file.Key == nil {
			continue
		}
		row.code = ""
		if a.keyImportProblem(row) != "" {
			return
		}
		selected = append(selected, app.KeyImport{Source: row.file.Source, Entry: strings.TrimSpace(row.name)})
	}
	if len(selected) == 0 {
		return
	}
	a.call(app.Request{Action: "import-keys", VaultID: a.state.VaultID, KeyImports: &selected}, func(app.Data) {
		a.keys.review = keyImportReview{}
		a.notice = a.t("已加密保存 %d 个密钥文件，原文件未改动", len(selected))
		a.query = ""
		a.selectEntry(selected[0].Entry)
	})
}

// failKeyImport keeps the review open and explains each rejected file. Files
// that were saved before the failure are no longer offered.
func (a *application) failKeyImport(files []app.KeyFile) {
	rows := a.keys.review.rows[:0]
	for _, row := range a.keys.review.rows {
		saved := false
		for _, file := range files {
			if file.Source == row.file.Source && file.Entry == strings.TrimSpace(row.name) {
				row.code, saved = file.Code, file.Saved
			}
		}
		if !saved {
			rows = append(rows, row)
		}
	}
	a.keys.review.rows = rows
}

func (a *application) keyDialogs(c *ui.Context) {
	if a.state.Locked {
		return
	}
	a.dialog(c, &a.keys.review.open, components.DialogOptions{Label: a.t("导入密钥文件"), DisableBackdropClose: true}, func(panel ui.Element) {
		width, height := c.Size()
		panel.Width(min(560, width-48))
		components.Text(c, a.t("导入密钥文件")).FontSize(scaledFontSize(c, 16)).Bold()
		muted(c, a.t("每个文件原样加密为一个条目，原文件不会被修改或删除。"))
		ready, blocked, unprotected := 0, false, false
		components.ScrollView(c, components.ScrollViewOptions{}).FillWidth().MaxHeight(max(160, height-300)).Children(func() {
			ui.Column(c).FillWidth().Gap(1).Dividers(1, c.Theme().Border).Children(func() {
				for i, row := range a.keys.review.rows {
					problem := a.keyImportProblem(row)
					if key := row.file.Key; key != nil {
						ready++
						blocked = blocked || problem != ""
						unprotected = unprotected || key.Protection == vault.KeyUnprotected
					}
					ui.Column(c).Key(row.file.Source).FillWidth().Padding(12, 0).Gap(8).Children(func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							components.Icon(c, keyIcon(row.file.Key)).Size(16, 16).Shrink(0).TextColor(c.Theme().TextMuted)
							ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
								components.Text(c, filepath.Base(row.file.Source)).SingleLine().Ellipsis("…").FontSize(scaledFontSize(c, 13)).Bold()
								if row.file.Key != nil {
									components.Text(c, a.keySummary(*row.file.Key)).Wrap().FontSize(scaledFontSize(c, 11)).TextColor(c.Theme().TextMuted)
								}
							})
							if iconButton(c, lucide.X(), a.t("不导入 %s", filepath.Base(row.file.Source)), components.ButtonGhost).Shrink(0).Disabled(a.busy).Clicked() {
								a.keys.review.rows = append(append([]*keyImportRow{}, a.keys.review.rows[:i]...), a.keys.review.rows[i+1:]...)
							}
						})
						if row.file.Key != nil {
							if textBox(c, &row.name, components.TextBoxOptions{}).FillWidth().Label(a.t("条目名称 %s", filepath.Base(row.file.Source))).Placeholder(a.t("例如：path/to/entry")).Disabled(a.busy).Changed() {
								row.code = ""
							}
						}
						if problem != "" {
							components.Text(c, problem).Wrap().FontSize(scaledFontSize(c, 12)).TextColor(c.Theme().Danger)
						}
					})
				}
			})
		})
		if unprotected {
			muted(c, a.t("部分私钥没有口令保护。可以正常导入，但导出后的文件任何人都能直接使用。"))
		}
		ui.Row(c).FillWidth().Wrap().Gap(8).Justify(ui.End).Children(func() {
			if components.Button(c, a.t("取消"), components.ButtonSecondary).Disabled(a.busy).Clicked() {
				a.keys.review.open = false
			}
			if components.Button(c, a.t("导入 %d 个文件", ready), components.ButtonPrimary).Disabled(a.busy || blocked || ready == 0).Clicked() {
				a.submitKeyImport()
			}
		})
	})
	if !a.keys.review.open {
		a.keys.review.rows = nil
	}
}

func keyIcon(key *vault.KeyInfo) *ui.SVG {
	switch {
	case key == nil:
		return lucide.TriangleAlert()
	case key.Role == vault.KeyCertificate:
		return lucide.FileBadge()
	}
	return lucide.FileKey()
}

func (a *application) keyRole(key vault.KeyInfo) string {
	switch key.Role {
	case vault.KeyPrivate:
		return a.t("私钥文件")
	case vault.KeyPublic:
		return a.t("公钥文件")
	case vault.KeyCertificate:
		return a.t("证书文件")
	case vault.KeyBundle:
		return a.t("证书与私钥")
	}
	return a.t("其他密钥数据")
}

func (a *application) keyProtection(key vault.KeyInfo) string {
	switch {
	case key.Protection == vault.KeyEncrypted:
		return a.t("有口令保护")
	case key.Protection == vault.KeyUnprotected:
		return a.t("无口令保护")
	case key.Format == "PKCS#12":
		return a.t("由证书密码决定，未检查")
	}
	return ""
}

func (a *application) keySize(size int) string {
	switch {
	case size < 1<<10:
		return a.t("%d 字节", size)
	case size < 1<<20:
		return a.t("%.1f KB", float64(size)/(1<<10))
	}
	return a.t("%.1f MB", float64(size)/(1<<20))
}

func (a *application) keySummary(key vault.KeyInfo) string {
	parts := []string{a.keyRole(key)}
	for _, part := range []string{key.Format, key.Algorithm, a.keySize(key.Size)} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if key.Protection != vault.KeyProtectionUnknown {
		parts = append(parts, a.keyProtection(key))
	}
	return strings.Join(parts, " · ")
}

// keyDetail replaces the login fields. While another entry is being read it
// keeps only descriptive values, never the content.
func (a *application) keyDetail(c *ui.Context, name string, key vault.KeyInfo, pending bool) {
	ui.Column(c).Key("key-heading").FillWidth().MinWidth(0).Margin(20, 0, 20, 0).Gap(4).Children(func() {
		components.Text(c, entryName(name)).FillWidth().FontSize(scaledFontSize(c, 24)).Bold().Wrap()
		components.Text(c, a.keyRole(key)).FillWidth().FontSize(scaledFontSize(c, 12)).TextColor(c.Theme().TextMuted).Wrap()
	})
	ui.Row(c).Key("key-actions").FillWidth().Wrap().Gap(8).Margin(0, 0, 16, 0).Children(func() {
		if components.Button(c, a.t("导出为文件…"), components.ButtonPrimary).Disabled(a.busy && !a.detailReadPending() || a.keys.export != nil).Clicked() && !pending {
			a.exportKeyEntry()
		}
		if key.Text && components.Button(c, a.t("复制内容"), components.ButtonOutline).Disabled(a.busy && !a.detailReadPending()).Clicked() && !pending {
			a.copyKeyContents()
		}
	})
	ui.Column(c).Key("key-card").Label(a.t("密钥信息")).FillWidth().Gap(1).Dividers(1, c.Theme().Border).Children(func() {
		a.keyContents(c, key, pending)
		for _, row := range [][2]string{
			{a.t("格式"), key.Format}, {a.t("算法"), key.Algorithm}, {a.t("口令保护"), a.keyProtection(key)},
			{a.t("大小"), a.keySize(key.Size)}, {a.t("公钥指纹"), key.Fingerprint}, {a.t("文件 SHA-256"), key.SHA256},
		} {
			if row[1] != "" {
				a.keyProperty(c, row[0], row[1])
			}
		}
		related := vault.RelatedKey(name, func(name string) bool {
			for _, entry := range a.state.Entries {
				if entry.Path == name {
					return true
				}
			}
			return false
		})
		if related != "" {
			ui.Row(c).Key("related-key").FillWidth().MinHeight(44).AlignItems(ui.Center).Gap(12).Children(func() {
				components.Text(c, a.t("配对条目")).Width(c.Theme().Rem(8)).Shrink(0).FontSize(scaledFontSize(c, 12)).TextColor(c.Theme().TextMuted)
				if components.Button(c, related, components.ButtonGhost).Label(a.t("打开配对条目 %s", related)).MinWidth(0).Shrink(1).Padding(4, 0).Border(0, c.Theme().Border).Clicked() && !pending {
					a.selectEntry(related)
				}
			})
		}
	})
	if key.Protection == vault.KeyUnprotected {
		ui.Column(c).Key("key-unprotected").Margin(16, 0, 0, 0).FillWidth().Children(func() {
			muted(c, a.t("此私钥没有口令保护，导出后的文件任何人都能直接使用。请只导出到安全的位置。"))
		})
	}
	ui.Column(c).Key("key-purpose").Margin(12, 0, 0, 0).FillWidth().Children(func() {
		muted(c, a.t("这是保存在密码库中的文件，与解锁密码库的恢复私钥无关。"))
	})
}

func (a *application) keyProperty(c *ui.Context, label, value string) {
	ui.Row(c).Key(label).FillWidth().MinHeight(44).Padding(12, 0).AlignItems(ui.Start).Gap(12).Children(func() {
		components.Text(c, label).Width(c.Theme().Rem(8)).Shrink(0).FontSize(scaledFontSize(c, 12)).TextColor(c.Theme().TextMuted)
		components.Text(c, value).Grow(1).MinWidth(0).Wrap().FontSize(scaledFontSize(c, 13))
	})
}

func (a *application) keyContents(c *ui.Context, key vault.KeyInfo, pending bool) {
	const field = "key-contents"
	revealed := !pending && (!key.Secret() || a.revealedFields[field])
	ui.Column(c).Key(field).FillWidth().Padding(12, 0).Gap(6).Children(func() {
		ui.Row(c).FillWidth().MinHeight(32).AlignItems(ui.Center).Children(func() {
			components.Text(c, a.t("文件内容")).Grow(1).FontSize(scaledFontSize(c, 11)).TextColor(c.Theme().TextMuted)
			if key.Text && key.Secret() {
				icon, label := lucide.Eye(), a.t("显示私钥内容")
				if revealed {
					icon, label = lucide.EyeOff(), a.t("隐藏私钥内容")
				}
				if iconButton(c, icon, label, components.ButtonGhost).Tooltip(label).Clicked() && !pending {
					if a.revealedFields == nil {
						a.revealedFields = map[string]bool{}
					}
					a.revealedFields[field] = !revealed
				}
			}
		})
		switch {
		case !key.Text:
			muted(c, a.t("二进制内容不能显示或复制，请导出为文件。"))
		case revealed && key.Size > maxShownKeyText:
			muted(c, a.t("内容较长，请复制或导出后查看。"))
		case revealed:
			components.Text(c, strings.ReplaceAll(strings.TrimRight(a.detail.Contents, "\r\n"), "\r\n", "\n")).Wrap().Font("monospace").FontSize(scaledFontSize(c, 12))
		default:
			components.Text(c, "••••••••••••").Font("monospace").FontSize(scaledFontSize(c, 13))
		}
	})
}

// The service copies the exact stored text, with the same expiry and session
// checks as a password.
func (a *application) copyKeyContents() {
	a.call(app.Request{Action: "copy", Entry: a.detail.Entry, Revision: a.detail.Revision, Field: "raw"}, func(app.Data) {
		a.notice = a.t("已复制密钥内容")
	})
}

// contentLocked entries can be renamed, but editing them as text would damage
// the file or turn a key into a login.
func contentLocked(d app.Data) bool { return d.Key != nil || d.Binary }

func (a *application) lockedContentNote(c *ui.Context) {
	muted(c, a.t("文件内容不能在这里修改。如需更换，请导入新文件。"))
	if extension := path.Ext(a.editor.originalPath); extension != "" {
		muted(c, a.t("请保留 %s 扩展名，以便识别文件类型。", extension))
	}
}
