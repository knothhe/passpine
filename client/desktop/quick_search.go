package desktop

import (
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
	"github.com/knothhe/passpine/client/app"
	"github.com/knothhe/passpine/client/assets"
	"github.com/knothhe/passpine/client/buildinfo"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

var quickSearchBrandIcon = ui.MustParseSVG(assets.MenuBarTemplateSVG)

func quickSearchOpenShortcut() string {
	if runtime.GOOS == "darwin" {
		return "⌘O"
	}
	return "Ctrl+O"
}

func quickSearchControlShortcut(key string) string {
	if runtime.GOOS == "darwin" {
		return "⌃" + key
	}
	return "Ctrl+" + key
}

func quickSearchKeycap(c *ui.Context, key string, primary bool) {
	t := c.Theme()
	foreground, background, border := t.TextMuted, t.Text.Alpha(.025), t.Border.Alpha(.35)
	if primary {
		foreground, background, border = t.AccentText, t.AccentText.Alpha(.03), t.AccentText.Alpha(.08)
	}
	ui.Row(c).Height(20).MinWidth(22).Padding(2, 5).Radius(4).Shrink(0).
		AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).Label(key).Role(ui.RoleNone).
		TextColor(foreground).Background(background).Border(1, border).Children(func() {
		var icon *ui.SVG
		switch key {
		case "↑":
			icon = lucide.ArrowUp()
		case "↓":
			icon = lucide.ArrowDown()
		case "↵":
			icon = lucide.CornerDownLeft()
		}
		if icon != nil {
			size := scaledFontSize(c, 12)
			components.Icon(c, icon).Size(size, size).TextColor(foreground).Role(ui.RoleNone)
		} else {
			components.Text(c, key).FontSize(scaledFontSize(c, 10)).FontWeight(500).SingleLine().Unselectable().TextColor(foreground)
		}
	})
}

// A panel has its own navigation and focus. Opening it must never change the
// manager's current page, search, selection, or unsaved editor.
type quickSearchWindow interface {
	Show()
	Hide()
	Focus()
	Invalidate()
	Destroy()
	Bounds() mygo.Rectangle
	SetBounds(mygo.Rectangle)
}

type quickSearchState struct {
	window                   quickSearchWindow
	mode                     string
	globalQuery, trayQuery   string
	visible, focusPending    bool
	nativeFocused            bool
	clearFeedback            bool
	query, passphrase        string
	errorText, operation     string
	refreshedUntil           time.Time
	selected                 int
	results                  []app.Entry
	list                     components.ListState
	searchRef, passphraseRef ui.Ref
	request                  uint64
	cacheReady               bool
	cachedVersion            uint64
	cachedCount              int
	cachedQuery, cachedVault string
	cachedResults            []app.Entry
	positionPath             string
	positionTimer            *time.Timer
	savedPosition            quickSearchPosition
	positionSaved            bool
	positionSaveFailed       bool
	pendingCopy              quickSearchCopy
}

// A locked result keeps only its path and action while authentication is in progress.
// The continuation belongs to this panel invocation and this vault session.
type quickSearchCopy struct {
	entry, vaultID, field string
	generation            uint64
}

func (pending quickSearchCopy) valid(a *application) bool {
	return pending.entry != "" && pending.vaultID == a.state.VaultID && pending.generation == a.generation && a.quick.visible && a.state.Configured && !a.state.Locked
}

// Spotlight starts horizontally centered in the upper portion of the current
// display. Use work-area coordinates so menu bars, docks, and secondary screens
// (including those with negative origins) are respected.
func quickSearchBounds(area mygo.Rectangle) mygo.Rectangle {
	width, height := min(660, area.Width), min(460, area.Height)
	return mygo.Rectangle{
		X:     area.X + (area.Width-width)/2,
		Y:     area.Y + min(area.Height*18/100, max(0, area.Height-height)),
		Width: width, Height: height,
	}
}

// Keep the dragged position while its display exists. If a monitor is removed,
// put the panel back at the Spotlight default on the display under the cursor;
// clamp a partially visible panel so its search and close controls stay usable.
func quickSearchPlacement(bounds mygo.Rectangle, areas []mygo.Rectangle, fallback mygo.Rectangle) mygo.Rectangle {
	best, overlap := mygo.Rectangle{}, 0
	for _, area := range areas {
		width := max(0, min(bounds.X+bounds.Width, area.X+area.Width)-max(bounds.X, area.X))
		height := max(0, min(bounds.Y+bounds.Height, area.Y+area.Height)-max(bounds.Y, area.Y))
		if width*height > overlap {
			best, overlap = area, width*height
		}
	}
	if overlap == 0 {
		return quickSearchBounds(fallback)
	}
	bounds.Width, bounds.Height = min(bounds.Width, best.Width), min(bounds.Height, best.Height)
	bounds.X = max(best.X, min(bounds.X, best.X+best.Width-bounds.Width))
	bounds.Y = max(best.Y, min(bounds.Y, best.Y+best.Height-bounds.Height))
	return bounds
}

func (a *application) placeQuickSearchWindow() {
	if _, native := a.quick.window.(*mygo.Window); !native {
		return
	}
	if a.quick.mode == quickSearchTray {
		anchor, area := a.trayQuickPanelAnchor()
		a.quick.window.SetBounds(trayQuickPanelBounds(anchor, area))
		return
	}
	areas := []mygo.Rectangle{}
	for _, display := range mygo.Screen.Displays() {
		areas = append(areas, display.WorkArea)
	}
	fallback := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	bounds := a.quick.window.Bounds()
	if placement := quickSearchPlacement(bounds, areas, fallback); placement != bounds {
		a.quick.window.SetBounds(placement)
	}
}

func quickSearchOptions(area mygo.Rectangle) mygo.WindowOptions {
	bounds := quickSearchBounds(area)
	return mygo.WindowOptions{
		Title: buildinfo.Name(), Width: bounds.Width, Height: bounds.Height,
		X: bounds.X, Y: bounds.Y, Hidden: true, Panel: true, Frameless: true,
		DisableResize:   true,
		BackgroundColor: nativeThemeBackground(app.ThemeStyleMonochrome),
	}
}

func (a *application) newQuickSearchWindow() {
	area := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	options := quickSearchOptions(area)
	if a.quick.mode == quickSearchTray {
		anchor, workArea := a.trayQuickPanelAnchor()
		bounds := trayQuickPanelBounds(anchor, workArea)
		options.X, options.Y, options.Width, options.Height = bounds.X, bounds.Y, bounds.Width, bounds.Height
	}
	options.BackgroundColor = nativeThemeBackground(a.themeSettings().ThemeStyle)
	options.Title = a.quickSearchTitle()
	if directory, ok := a.service.(interface{ DataDirectory() string }); ok {
		a.quick.positionPath = filepath.Join(directory.DataDirectory(), quickSearchPositionFile)
	}
	areas := []mygo.Rectangle{}
	for _, display := range mygo.Screen.Displays() {
		areas = append(areas, display.WorkArea)
	}
	a.restoreQuickSearchPosition(&options, areas, area)
	options.Content = ui.View(a.quickSearchView)
	window := mygo.NewWindow(options)
	a.quick.window = window
	a.updateNativeIcons()
	// NewWindow treats (0, 0) as centering; an explicit saved origin must win.
	if a.quick.mode == quickSearchTray || a.quick.positionSaved {
		window.SetBounds(mygo.Rectangle{X: options.X, Y: options.Y, Width: options.Width, Height: options.Height})
	}
	window.OnMove(a.queueQuickSearchPositionSave)
	window.OnClose(func(event *mygo.CloseEvent) {
		if !a.closing {
			event.PreventDefault()
			a.hideQuickSearch()
		}
	})
	window.OnBlur(a.quickSearchBlurred)
	window.OnFocus(func() { a.quick.nativeFocused = true })
	window.OnClosed(a.quickSearchClosed)
}

func (a *application) quickSearchBlurred() {
	if window, native := a.quick.window.(*mygo.Window); native {
		// Hiding and immediately showing a GTK window can deliver its old
		// blur after the new show. Only dismiss after this show gained focus.
		if !a.quick.nativeFocused || window.IsFocused() {
			return
		}
		a.quick.nativeFocused = false
	}
	// The OS authentication prompt temporarily takes focus from the panel.
	if a.quick.operation != "device-unlock" {
		a.hideQuickSearch()
	}
}

func (a *application) quickSearchClosed() {
	a.quick.window = nil
	a.quick.visible = false
	a.updateTrayHighlight()
}

func (a *application) quickSearch() {
	a.openQuickSearch(quickSearchGlobal)
}

func (a *application) trayQuickPanel() {
	if a.quick.visible && a.quick.mode == quickSearchTray {
		a.hideQuickSearch()
		return
	}
	a.openQuickSearch(quickSearchTray)
}

func (a *application) openQuickSearch(mode string) {
	if a.closing || a.updates.confirmOpen || a.updates.preparing {
		return
	}
	target := "quick"
	if mode == quickSearchTray {
		target = "tray"
	}
	if a.initializing {
		a.lifecycle.resumeTarget = target
		return
	}
	if a.resumeLightweightUI(target) {
		return
	}
	changed := a.setQuickSearchMode(mode)
	if !a.quick.visible {
		a.quick.nativeFocused = false
	}
	if a.quick.window == nil {
		a.newQuickSearchWindow()
	} else if changed && mode == quickSearchGlobal {
		a.restoreGlobalQuickSearchBounds()
	}
	a.quick.visible, a.quick.focusPending = true, true
	a.updateTrayHighlight()
	a.updateLightweightTimer(time.Now())
	a.quick.errorText, a.quick.clearFeedback = "", true
	a.quick.refreshedUntil = time.Time{}
	a.placeQuickSearchWindow()
	if window, ok := a.quick.window.(*mygo.Window); ok {
		window.SetTitle(a.quickSearchTitle())
	}
	a.quick.window.Show()
	a.lastInput = time.Now()
	a.queueMetadataRefresh(false)
	a.invalidateQuickSearch()
}

func (a *application) toggleQuickSearch() {
	if a.quick.visible && a.quick.mode == quickSearchGlobal {
		a.hideQuickSearch()
		return
	}
	a.quickSearch()
}

func (a *application) hideQuickSearch() {
	a.saveQuickSearchPosition()
	a.quick.visible = false
	a.updateTrayHighlight()
	a.quick.passphrase = ""
	a.quick.pendingCopy = quickSearchCopy{}
	a.quick.errorText, a.quick.clearFeedback = "", true
	a.quick.refreshedUntil = time.Time{}
	a.quick.request++
	if a.quick.window != nil {
		a.quick.window.Hide()
	}
	a.updateLightweightTimer(time.Now())
}

func (a *application) closeQuickSearch() {
	a.saveQuickSearchPosition()
	window := a.quick.window
	a.quick.window = nil
	a.quick.visible = false
	a.updateTrayHighlight()
	a.clearQuickSearchSecrets()
	if window != nil {
		window.Destroy()
	}
}

func (a *application) clearQuickSearchSecrets() {
	a.quick.passphrase = ""
	a.quick.errorText, a.quick.clearFeedback = "", true
	a.quick.refreshedUntil = time.Time{}
	a.quick.results, a.quick.cachedResults = nil, nil
	a.quick.cacheReady = false
	a.quick.selected = 0
	a.quick.operation = ""
	a.quick.pendingCopy = quickSearchCopy{}
	a.quick.request++
	a.quick.focusPending = true
}

func (a *application) invalidateQuickSearch() {
	if a.quick.window != nil && a.quick.visible && !a.closing {
		a.quick.window.Invalidate()
	}
}

func (a *application) quickSearchEntries() []app.Entry {
	q := &a.quick
	if !a.state.Configured || a.state.Locked && !a.state.Settings.BrowseWhileLocked {
		q.cacheReady = false
		q.cachedResults = nil
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(q.query))
	if q.cacheReady && q.cachedVersion == a.entriesVersion && q.cachedCount == len(a.state.Entries) && q.cachedVault == a.state.VaultID && q.cachedQuery == query {
		return q.cachedResults
	}
	var result []app.Entry
	for _, entry := range a.state.Entries {
		if query == "" || strings.Contains(strings.ToLower(entry.Path), query) {
			result = append(result, entry)
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		return strings.ToLower(result[i].Path) < strings.ToLower(result[j].Path)
	})
	q.cacheReady, q.cachedVersion, q.cachedCount = true, a.entriesVersion, len(a.state.Entries)
	q.cachedVault, q.cachedQuery, q.cachedResults = a.state.VaultID, query, result
	return result
}

func (a *application) prepareQuickSearchList() {
	q := &a.quick
	if q.pendingCopy.entry != "" && (q.pendingCopy.vaultID != a.state.VaultID || q.pendingCopy.generation != a.generation || !a.state.Configured) {
		q.pendingCopy = quickSearchCopy{}
		q.passphrase = ""
		q.focusPending = true
	}
	q.results = a.quickSearchEntries()
	q.selected = max(0, min(q.selected, len(q.results)-1))
	if q.list.Selected == nil {
		q.list = components.ListState{
			Selected: &q.selected,
			Key:      func(i int) any { return q.results[i].Path },
			Label:    func(i int) string { return q.results[i].Name },
			OnChange: func() { a.lastInput = time.Now() },
			OnSubmit: func(int) { a.copyQuickSearchResult() },
		}
	}
}

func (a *application) quickSearchView(c *ui.Context) {
	c.SetTheme(a.clientTheme(c))
	a.prepareQuickSearchList()
	c.OnShortcut(0, ui.KeyEscape, a.hideQuickSearch)
	c.OnShortcut(ui.Cmd, ui.KeyW, a.hideQuickSearch)
	c.OnShortcut(ui.Cmd, ui.KeyF, func() { a.quick.searchRef.Focus() })
	tray := a.quick.mode == quickSearchTray
	if !tray {
		c.OnShortcut(ui.Cmd, ui.KeyO, a.openQuickSearchInManager)
		c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyL, a.lock)
	}
	c.OnShortcut(ui.Ctrl, ui.KeyN, func() { a.moveQuickSearchSelection(1) })
	c.OnShortcut(ui.Ctrl, ui.KeyP, func() { a.moveQuickSearchSelection(-1) })
	glassy := a.glassChrome()
	panel := ui.Column(c).Fill().Radius(14).Clip()
	if glassy {
		// The panel paints its own backdrop for the body's glass to refract.
		glassBackdrop(c, panel)
		panel.Border(1, glassRim(c.Theme()))
	} else {
		panel.Background(c.Theme().Background).Border(1, c.Theme().Border)
	}
	panel.Children(func() {
		header := ui.Row(c).FillWidth().Height(38).Padding(6, 16).AlignItems(ui.Center).Gap(7)
		if !tray {
			header = header.DragWindow()
		}
		header.Children(func() {
			components.Icon(c, quickSearchBrandIcon).Size(16, 16).TextColor(c.Theme().TextMuted)
			components.Text(c, a.t(buildinfo.Name())).FontSize(scaledFontSize(c, 11)).TextColor(c.Theme().TextMuted).Shrink(0)
			if components.Button(c, "esc", components.ButtonGhost).Label(a.t("关闭快速搜索")).Tooltip(a.t("关闭快速搜索")).Height(25).Padding(3, 5).FontSize(scaledFontSize(c, 10)).TextColor(c.Theme().TextMuted).Shrink(0).Clicked() {
				a.hideQuickSearch()
			}
			ui.Spacer(c)
			components.Text(c, a.state.VaultName).FontSize(scaledFontSize(c, 11)).TextColor(c.Theme().TextMuted).SingleLine().MinWidth(0).MaxWidth(110).Tooltip(a.state.VaultName)
			a.quickSearchHeaderActions(c)
		})
		inset := float32(0)
		if glassy {
			inset = 8
		}
		ui.Column(c).Key("quick-search-body-inset").FillWidth().Grow(1).MinHeight(0).Padding(0, inset, inset, inset).Gap(inset).Children(func() {
			if glassy && a.state.Configured && !a.quickSearchNeedsUnlock() {
				a.quickSearchGlassField(c)
			}
			body := ui.Column(c).Key("quick-search-body").Fill().MinWidth(0).MinHeight(0)
			if glassy {
				radius, tint := float32(12), glassContentTint(c.Theme())
				body.Radius(radius).Clip().Material(glass.Glass{}).Draw(func(p *ui.Painter, r ui.Rect) {
					p.Fill(r, tint, radius)
				})
			}
			body.Children(func() { a.quickSearchBody(c, tray) })
		})
	})
	if a.quick.clearFeedback {
		c.CloseToast("quick-search-error")
		a.quick.clearFeedback = false
	}
	if a.quick.errorText != "" {
		c.AddToast(ui.Toast{ID: "quick-search-error", Title: a.t("操作未完成"), Description: a.t(a.quick.errorText), Type: components.ToastError, Timeout: -1})
		a.quick.errorText = ""
	}
	components.Toasts(c, components.ToastOptions{Inset: 48})
}

// quickSearchBody holds the results or state view and the action footer.
func (a *application) quickSearchBody(c *ui.Context, tray bool) {
	if !a.state.Configured {
		a.quickSearchEmptyView(c, a.t("先设置一个密码库"), a.t("打开主窗口创建或选择密码库"))
	} else if a.quickSearchNeedsUnlock() {
		a.quickSearchUnlockView(c)
	} else {
		a.quickSearchResultsView(c)
	}
	ui.Box(c).FillWidth().Height(1).Background(c.Theme().Border)
	ui.Row(c).FillWidth().Height(48).Padding(8, 16).AlignItems(ui.Center).Gap(10).Children(func() {
		if a.state.Configured && !a.quickSearchNeedsUnlock() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Shrink(0).Children(func() {
				ui.Row(c).Gap(3).Children(func() {
					quickSearchKeycap(c, "↑", false)
					quickSearchKeycap(c, "↓", false)
				})
				if !tray {
					ui.Row(c).Gap(3).Tooltip("Ctrl+N / Ctrl+P").Children(func() {
						quickSearchKeycap(c, quickSearchControlShortcut("N"), false)
						quickSearchKeycap(c, quickSearchControlShortcut("P"), false)
					})
				}
				components.Text(c, a.t("选择")).FontSize(scaledFontSize(c, 11)).SingleLine().TextColor(c.Theme().TextMuted)
			})
		}
		ui.Spacer(c)
		if !tray && components.Button(c, "", components.ButtonGhost).Label(a.t("打开主窗口")).Height(30).Padding(5, 9).Gap(9).Shrink(0).Children(func() {
			components.Text(c, a.t("打开主窗口")).FontSize(scaledFontSize(c, 12)).SingleLine()
			quickSearchKeycap(c, quickSearchOpenShortcut(), false)
		}).Clicked() {
			a.openQuickSearchInManager()
		}
		if a.state.Configured && !a.quickSearchNeedsUnlock() {
			label := a.t("复制密码")
			if a.quick.operation == "copy" {
				label = a.t("正在复制…")
			}
			if components.Button(c, "", components.ButtonPrimary).Label(label).Height(30).Padding(5, 12).Gap(10).Shrink(0).Disabled(a.busy || len(a.quick.results) == 0).Children(func() {
				components.Text(c, label).FontSize(scaledFontSize(c, 12)).SingleLine()
				quickSearchKeycap(c, "↵", true)
			}).Clicked() {
				a.copyQuickSearchResult()
			}
		}
	})
}

// quickSearchInput binds the search field's keys, focus and results.
func (a *application) quickSearchInput(c *ui.Context, input ui.Element) {
	q := &a.quick
	input.Ref(&q.searchRef).Label(a.t("快速搜索条目")).Placeholder(a.t("搜索名称或路径…"))
	input.OnShortcut(0, ui.KeyDown, func() { a.moveQuickSearchSelection(1) })
	input.OnShortcut(0, ui.KeyUp, func() { a.moveQuickSearchSelection(-1) })
	// macOS text fields consume Control N/P as caret navigation before
	// ordinary shortcuts. Handle these keys before the native text editor.
	input.OnTextKey(func(key ui.TextKey) bool {
		if key.Mods == ui.Ctrl && (key.Key == ui.KeyN || key.Key == ui.KeyP) {
			delta := 1
			if key.Key == ui.KeyP {
				delta = -1
			}
			a.moveQuickSearchSelection(delta)
			return true
		}
		return false
	})
	if q.focusPending {
		q.searchRef.Focus()
		q.focusPending = false
	}
	if input.Changed() {
		q.selected = 0
		a.lastInput = time.Now()
		q.results = a.quickSearchEntries()
		q.list.ScrollTo(0, ui.Start)
	}
	if input.Submitted() {
		a.copyQuickSearchResult()
	}
}

// quickSearchGlassField is the glass style's Spotlight-like search capsule:
// a pane of Liquid Glass with a borderless field, whose rim warms to the
// accent while it has focus instead of drawing an opaque, outlined input.
func (a *application) quickSearchGlassField(c *ui.Context) {
	t := c.Theme()
	const height = 36
	capsule := ui.Row(c).Key("quick-search-field").FillWidth().Height(height).Shrink(0).
		Padding(0, 12).Gap(8).AlignItems(ui.Center).Radius(height / 2).
		Material(glass.Glass{Tint: glassPanelTint(t)})
	focused := c.Resolve(a.quick.searchRef).Focused()
	if focused {
		capsule.Border(1, t.Accent.Alpha(.45))
	} else {
		capsule.Border(1, glassRim(t))
	}
	capsule.Children(func() {
		components.Icon(c, lucide.Search()).Size(15, 15).Shrink(0).TextColor(t.TextMuted)
		input := ui.TextInputBase(c, &a.quick.query).Grow(1).MinWidth(0).FillHeight().
			Background(ui.Transparent).Border(0, ui.Transparent).Padding(0).
			FontSize(scaledFontSize(c, 14))
		a.quickSearchInput(c, input)
	})
}

func (a *application) quickSearchResultsView(c *ui.Context) {
	q := &a.quick
	entryTextScale := c.Theme().FontSize / 12
	top := float32(0)
	if a.glassChrome() {
		// The search field floats in its own capsule above this card.
		top = 10
	}
	ui.Column(c).FillWidth().Grow(1).MinHeight(0).Padding(top, 14, 10, 14).Gap(10).Children(func() {
		if !a.glassChrome() {
			a.quickSearchInput(c, textBox(c, &q.query, components.TextBoxOptions{LeadingIcon: lucide.Search()}).
				FillWidth().Height(36).FontSize(scaledFontSize(c, 14)))
		}
		ui.Row(c).FillWidth().Padding(0, 6).Children(func() {
			label := a.countLabel(len(q.results))
			if q.operation == "configure" {
				label = a.t("正在刷新…")
			} else if remaining := q.refreshedUntil.Sub(c.Now()); remaining > 0 {
				label += " · " + a.t("已刷新")
				c.After(remaining)
			}
			components.Text(c, label).FontSize(scaledFontSize(c, 11)).TextColor(c.Theme().TextMuted)
		})
		if len(q.results) == 0 {
			ui.Column(c).FillWidth().Grow(1).AlignItems(ui.Center).Justify(ui.Center).Gap(10).Children(func() {
				components.Icon(c, lucide.SearchX).Size(28, 28).TextColor(c.Theme().TextMuted)
				muted(c, a.t("没有匹配的条目"))
			})
			return
		}
		components.List(c, &q.list, len(q.results), func(i int) {
			entry := q.results[i]
			row := ui.Row(c).FillWidth().MinHeight(50).Padding(0, 5, 0, 0).Gap(3).AlignItems(ui.Center).Radius(c.Theme().Radius)
			if i == q.selected && (isMonochromePalette(c.Theme()) || a.glassChrome()) {
				row.Background(c.Theme().Selection)
			}
			row.Children(func() {
				open := ui.ButtonBase(c).Column().AlignItems(ui.Start).Grow(1).Shrink(1).MinWidth(0).MinHeight(50).
					Padding(6, 7).Gap(3).Justify(ui.Center).Radius(c.Theme().Radius).Role(ui.RoleButton).Label(entry.Path).Tooltip(entry.Path).Disabled(a.busy)
				if open.Hovered() && !a.busy {
					open.Background(c.Theme().SurfaceHover)
				}
				field := "password"
				if entry.Key {
					// A key file has no password to copy; show it instead.
					field = "details"
				}
				a.bindQuickSearchEntryAction(open, i, field)
				open.Children(func() {
					folder := entry.Folder
					if folder == "" {
						folder = a.state.VaultName
					}
					components.Text(c, folder).FontSize(10 * entryTextScale).FixedLineHeight(14 * entryTextScale).TextColor(c.Theme().TextMuted).SingleLine()
					components.Text(c, entry.Name).FontSize(12.5 * entryTextScale).FixedLineHeight(18 * entryTextScale).FontWeight(500).SingleLine()
				})
				ui.Row(c).AlignItems(ui.Center).Shrink(0).Children(func() {
					if !entry.Key {
						a.quickSearchEntryButton(c, lucide.UserRound(), a.t("复制用户名 %s", entry.Name), i, "username")
						a.quickSearchEntryButton(c, lucide.KeyRound(), a.t("复制密码 %s", entry.Name), i, "password")
					}
					a.quickSearchEntryButton(c, lucide.ChevronRight(), a.t("查看条目 %s", entry.Name), i, "details")
				})
			})
		}).FillWidth().Grow(1)
	})
}

func (a *application) quickSearchEmptyView(c *ui.Context, title, description string) {
	ui.Column(c).FillWidth().Grow(1).Padding(30).AlignItems(ui.Center).Justify(ui.Center).Gap(12).Children(func() {
		components.Icon(c, lucide.FolderKey()).Size(32, 32).TextColor(c.Theme().Accent)
		components.Text(c, title).FontSize(scaledFontSize(c, 19)).Bold()
		muted(c, description)
	})
}

func (a *application) quickSearchUnlockView(c *ui.Context) {
	ui.Column(c).FillWidth().Grow(1).Padding(24, 70).AlignItems(ui.Center).Justify(ui.Center).Gap(16).Children(func() {
		components.Icon(c, lucide.LockKeyhole()).Size(30, 30).TextColor(c.Theme().Accent)
		title := a.t("解锁以快速搜索")
		if a.quick.pendingCopy.entry != "" {
			title = a.t("解锁以复制密码")
			if a.quick.pendingCopy.field == "username" {
				title = a.t("解锁以复制用户名")
			} else if a.quick.pendingCopy.field == "details" {
				title = a.t("解锁以查看条目")
			}
		}
		components.Text(c, title).FontSize(scaledFontSize(c, 20)).Bold()
		description := a.t("验证后即可搜索并复制密码")
		if a.quick.pendingCopy.field == "username" {
			description = a.t("验证后即可复制所选条目的用户名")
		} else if a.quick.pendingCopy.field == "details" {
			description = a.t("验证后将在主窗口打开所选条目")
		}
		muted(c, description)
		if a.quick.pendingCopy.entry != "" && a.state.Settings.BrowseWhileLocked {
			components.Text(c, entryName(a.quick.pendingCopy.entry)).Bold().SingleLine()
		}
		if a.state.DeviceUnlockEnrolled && a.state.Settings.DeviceUnlock {
			if components.Button(c, a.t("使用系统验证"), components.ButtonPrimary).FillWidth().Disabled(a.busy || !a.state.DeviceUnlockAvailable).Clicked() {
				a.unlockQuickSearch("device")
			}
			if !a.state.DeviceUnlockAvailable {
				muted(c, a.t("系统解锁暂不可用，请打开主窗口检查安全设置"))
			}
		} else {
			input := a.passwordInput(c, &a.quick.passphrase, a.t("快速搜索私钥口令"), a.t("私钥口令"), a.busy).Ref(&a.quick.passphraseRef)
			if a.quick.focusPending {
				a.quick.passphraseRef.Focus()
				a.quick.focusPending = false
			}
			if input.Submitted() || components.Button(c, a.t("解锁"), components.ButtonPrimary).FillWidth().Disabled(a.busy || a.quick.passphrase == "").Clicked() {
				a.unlockQuickSearch("")
			}
		}
		if a.quick.pendingCopy.entry != "" && a.state.Settings.BrowseWhileLocked {
			if components.Button(c, a.t("返回搜索"), components.ButtonGhost).Disabled(a.busy).Clicked() {
				a.quick.pendingCopy = quickSearchCopy{}
				a.quick.passphrase = ""
				a.quick.focusPending = true
				a.quick.request++
			}
		}
	})
}

func (a *application) quickSearchNeedsUnlock() bool {
	return a.state.Locked && (!a.state.Settings.BrowseWhileLocked || a.quick.pendingCopy.entry != "")
}

func (a *application) moveQuickSearchSelection(delta int) {
	if a.quickSearchNeedsUnlock() || len(a.quick.results) == 0 {
		return
	}
	a.quick.selected = max(0, min(len(a.quick.results)-1, a.quick.selected+delta))
	a.quick.list.ScrollIntoView(a.quick.selected)
	a.lastInput = time.Now()
	a.invalidateQuickSearch()
}

func (a *application) copyQuickSearchResult() {
	field := "password"
	if index := a.quick.selected; index >= 0 && index < len(a.quick.results) && a.quick.results[index].Key {
		field = "details"
	}
	a.activateQuickSearchEntry(a.quick.selected, field)
}

func (a *application) activateQuickSearchEntry(index int, field string) {
	q := &a.quick
	if a.busy || !q.visible || !a.state.Configured || index < 0 || index >= len(q.results) {
		return
	}
	q.selected = index
	entry := q.results[index].Path
	a.lastInput = time.Now()
	if a.state.Locked {
		if !a.state.Settings.BrowseWhileLocked {
			return
		}
		q.pendingCopy = quickSearchCopy{entry: entry, vaultID: a.state.VaultID, field: field, generation: a.generation}
		q.passphrase, q.errorText, q.clearFeedback = "", "", true
		q.focusPending = true
		if a.state.Settings.DeviceUnlock && a.state.DeviceUnlockEnrolled && a.state.DeviceUnlockAvailable {
			a.unlockQuickSearch("device")
		}
		a.invalidateQuickSearch()
		return
	}
	a.completeQuickSearchEntryAction(entry, field)
}

func (a *application) completeQuickSearchEntryAction(entry, field string) {
	if field == "details" {
		a.openQuickSearchEntryInManager(entry)
		return
	}
	if field == "" {
		field = "password"
	}
	a.callQuickSearch(app.Request{Action: "copy", Entry: entry, Field: field})
}

func (a *application) unlockQuickSearch(mode string) {
	request := app.Request{Action: "unlock", Mode: mode}
	if mode != "device" {
		request.Passphrase = a.quick.passphrase
	}
	a.callQuickSearch(request)
}

// Reuse the application's request lifecycle and the service's clipboard lease.
// Copy never reads a decrypted document into the panel's presentation state.
func (a *application) callQuickSearch(request app.Request) {
	if a.busy || a.closing || a.updates.preparing || a.service == nil || !a.quick.visible {
		return
	}
	request.VaultID = a.state.VaultID
	a.busy, a.backgroundBusy = true, false
	a.activeRequestAction = request.Action
	a.quick.operation = request.Action
	if request.Action == "unlock" && request.Mode == "device" {
		a.quick.operation = "device-unlock"
	}
	a.quick.errorText, a.quick.clearFeedback = "", true
	a.quick.request++
	id, generation, pendingCopy := a.quick.request, a.generation, a.quick.pendingCopy
	entriesVersion := a.state.EntriesVersion
	query := a.quick.query
	selectedPath := ""
	if request.Action == "configure" && a.quick.selected >= 0 && a.quick.selected < len(a.quick.results) {
		selectedPath = a.quick.results[a.quick.selected].Path
	}
	a.lastInput = time.Now()
	go func() {
		response := a.service.Execute(request)
		a.runOnMain(func() {
			if a.closing || generation != a.generation {
				return
			}
			if a.state.VaultID != request.VaultID {
				// Another surface may have changed the vault while an OS prompt
				// was open. Its late snapshot cannot restore the previous vault.
				a.busy, a.backgroundBusy = false, false
				a.activeRequestAction, a.quick.operation = "", ""
				a.invalidate()
				return
			}
			active := a.quick.visible && a.quick.request == id && a.state.VaultID == request.VaultID
			a.quick.operation = ""
			a.receiveResponse(generation, response, func(d app.Data) {
				if request.Action == "configure" {
					if d.EntriesVersion != entriesVersion {
						a.metadataEpoch++
						a.dropDetail()
						a.cacheReady = false
					}
					if active && a.quick.visible && a.quick.request == id {
						a.quick.cacheReady = false
						a.prepareQuickSearchList()
						if a.quick.query == query {
							for i, entry := range a.quick.results {
								if entry.Path == selectedPath {
									a.quick.selected = i
									a.quick.list.ScrollIntoView(i)
									break
								}
							}
						}
						a.quick.refreshedUntil = time.Now().Add(3 * time.Second)
					}
				}
				if request.Action == "unlock" {
					if !a.state.Locked {
						a.lastInput = time.Now()
					}
					if active {
						a.quick.passphrase = ""
						a.quick.focusPending = true
						if a.quick.window != nil {
							a.quick.window.Focus()
						}
						if pendingCopy == a.quick.pendingCopy {
							a.quick.pendingCopy = quickSearchCopy{}
							if pendingCopy.valid(a) {
								a.completeQuickSearchEntryAction(pendingCopy.entry, pendingCopy.field)
							}
						}
					}
				}
				if active && request.Action == "copy" {
					a.hideQuickSearch()
				}
			})
			if response.Status != "ok" {
				if active {
					a.quick.errorText = a.errorText
				}
				a.errorText = ""
			}
			a.invalidate()
		})
	}()
	a.invalidate()
}

func (a *application) openQuickSearchInManager() {
	a.hideQuickSearch()
	if !a.editor.open {
		a.query = a.quick.query
		a.navigate("entries", "all")
		if a.quick.selected >= 0 && a.quick.selected < len(a.quick.results) {
			a.selectEntry(a.quick.results[a.quick.selected].Path)
		}
	}
	a.show()
}
