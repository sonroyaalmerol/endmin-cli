// Package browser gives a model a real web browser, headless Chromium driven
// with Playwright, to look at and use web pages: the app a coding task
// builds, running on localhost, or a site's documentation. The model reads a
// page as Playwright's accessibility snapshot for AI, in which every element
// it can act on has a ref, and acts on refs, so it never guesses selectors.
//
// The driver and Chromium are downloaded once, after the user agreed. Only
// http and https pages open, downloads are refused, and what the model reads
// is cut to a size, as a snapshot can be long.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/mxschmitt/playwright-go"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// Name is the tool's name.
const Name = "browser"

// ActionScreenshot is the action that shows the model the page.
const ActionScreenshot = "screenshot"

const (
	actionTimeout   = 15 * time.Second
	navigateTimeout = 45 * time.Second
	maxSnapshot     = 12 << 10
	maxConsole      = 50
	maxWait         = 30 * time.Second

	optionDownload = "Download them"
	optionNo       = "Not now"
)

// Approver asks the user to choose.
type Approver interface {
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
}

// Deps are what the browser needs.
type Deps struct {
	// Approver is asked before the driver and Chromium are downloaded.
	Approver Approver
	// Dir keeps the driver, and the screenshots under Dir/screenshots.
	Dir string
}

// Browser is one browser, with one page, shared by every model of a
// session. It starts on first use and stops with Close.
type Browser struct {
	deps    Deps
	mu      sync.Mutex
	pw      *playwright.Playwright
	browser playwright.Browser
	page    playwright.Page
	shots   int
	// last is the last snapshot the model read, of lastURL; an action
	// answers with what changed since.
	last    string
	lastURL string
	// console has a lock of its own: Playwright reports messages on its own
	// goroutine while an action holds mu.
	consoleMu sync.Mutex
	console   []string
}

// New makes a browser that starts when first used.
func New(deps Deps) *Browser { return &Browser{deps: deps} }

var description = prompt.New("browser/tool", "Use a headless web browser. open loads a URL (http or https, such as the app you are building on localhost) and returns the page as an accessibility snapshot, in which each element you can act on has a ref such as {{lit \"e12\"}}. click, fill, select and press act on a ref and return only what changed on the page; snapshot returns the whole page, or with ref only that element's part. wait waits for text to appear. console returns the page's console messages and errors, screenshot shows you the visible page, or with ref one element, as an image and saves it; width and theme set how wide the page is and whether it is light or dark, and stay set, back goes back, close closes the browser. To read or use a page, snapshots are enough and far cheaper. To judge how a page looks, only a screenshot will do: whenever you build or change UI, take them, at a desktop and a phone width.")

func Description() prompt.Text { return description.Text() }

// Tool is the browser tool.
func (b *Browser) Tool() toolloop.Tool {
	return toolloop.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        Name,
			Description: Description().String(),
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
				`"action":{"type":"string","enum":["open","snapshot","click","fill","select","press","wait","back","console","screenshot","close"]},` +
				`"url":{"type":"string","description":"open: the URL"},` +
				`"ref":{"type":"string","description":"click, fill, select, press: the element's ref from the last snapshot; snapshot, screenshot: only this element's part"},` +
				`"text":{"type":"string","description":"fill: the text to type; wait: the text to wait for"},` +
				`"values":{"type":"array","items":{"type":"string"},"description":"select: the options to choose"},` +
				`"width":{"type":"integer","minimum":320,"maximum":2560,"description":"open, screenshot: the page's width in pixels, such as ` + strconv.Itoa(DesktopWidth) + ` for a desktop or ` + strconv.Itoa(PhoneWidth) + ` for a phone"},` +
				`"theme":{"type":"string","enum":["light","dark"],"description":"open, screenshot: the color scheme the page is asked for"},` +
				`"key":{"type":"string","description":"press: a key such as Enter or Control+A"},` +
				`"submit":{"type":"boolean","description":"fill: press Enter after typing"}}}`),
		},
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			text, _, err := b.run(ctx, raw)
			return text, err
		},
		RunImages: b.run,
	}
}

// run runs one action; a screenshot comes back as an image too.
func (b *Browser) run(ctx context.Context, raw json.RawMessage) (string, []llm.Image, error) {
	var args struct {
		Action, URL, Ref, Text, Key string
		Values                      []string
		Submit                      bool
		Width                       int
		Theme                       string
	}
	if err := toolloop.DecodeArgs(raw, &args); err != nil {
		return "", nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if args.Action == "close" {
		return "The browser is closed.", nil, b.stop()
	}
	if err := b.start(ctx); err != nil {
		return "", nil, err
	}
	if err := b.show(args.Width, args.Theme); err != nil {
		return "", nil, err
	}
	if args.Action == ActionScreenshot {
		return b.screenshot(args.Ref)
	}
	text, err := b.act(ctx, args.Action, args.URL, args.Ref, args.Text, args.Key, args.Values, args.Submit)
	return text, nil, err
}

// phoneWidth is the widest page shown as tall as a phone's screen.
const phoneWidth = 600

// show sets the width and the color scheme of the page, when given.
func (b *Browser) show(width int, theme string) error {
	if width > 0 {
		height := 800
		if width <= phoneWidth {
			height = 844
		}
		if err := b.page.SetViewportSize(width, height); err != nil {
			return fmt.Errorf("browser: set the width: %w", err)
		}
	}
	if theme != "" {
		scheme := playwright.ColorSchemeLight
		if theme == "dark" {
			scheme = playwright.ColorSchemeDark
		}
		if err := b.page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: scheme}); err != nil {
			return fmt.Errorf("browser: set the theme: %w", err)
		}
	}
	return nil
}

// Close stops the browser and the driver.
func (b *Browser) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stop()
}

func (b *Browser) stop() error {
	var err error
	if b.browser != nil {
		err = b.browser.Close()
	}
	if b.pw != nil {
		err = errors.Join(err, b.pw.Stop())
	}
	b.pw, b.browser, b.page, b.last, b.lastURL = nil, nil, nil, "", ""
	b.takeConsole()
	return err
}

func (b *Browser) options() *playwright.RunOptions {
	return &playwright.RunOptions{
		DriverDirectory:  filepath.Join(b.deps.Dir, "driver"),
		Browsers:         []string{"chromium"},
		OnlyInstallShell: true,
		Verbose:          false,
		Stdout:           io.Discard,
		Stderr:           io.Discard,
	}
}

// start starts the browser, downloading it first when the user agrees.
func (b *Browser) start(ctx context.Context) error {
	if b.page != nil && !b.page.IsClosed() {
		return nil
	}
	if b.pw == nil {
		pw, err := playwright.Run(b.options())
		if err != nil {
			if err := b.install(ctx); err != nil {
				return err
			}
			if pw, err = playwright.Run(b.options()); err != nil {
				return fmt.Errorf("browser: start Playwright: %w", err)
			}
		}
		b.pw = pw
	}
	if b.browser == nil {
		browser, err := b.pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: playwright.Bool(true)})
		if err != nil {
			if strings.Contains(err.Error(), "Executable doesn't exist") {
				if err := b.install(ctx); err != nil {
					return err
				}
				browser, err = b.pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: playwright.Bool(true)})
			}
			if err != nil {
				return fmt.Errorf("browser: launch Chromium: %w", err)
			}
		}
		b.browser = browser
	}
	page, err := b.browser.NewPage(playwright.BrowserNewPageOptions{AcceptDownloads: playwright.Bool(false)})
	if err != nil {
		return fmt.Errorf("browser: open a page: %w", err)
	}
	page.SetDefaultTimeout(float64(actionTimeout.Milliseconds()))
	page.SetDefaultNavigationTimeout(float64(navigateTimeout.Milliseconds()))
	page.OnConsole(func(m playwright.ConsoleMessage) { b.record(m.Type() + ": " + m.Text()) })
	page.OnPageError(func(err error) { b.record("page error: " + err.Error()) })
	b.page = page
	return nil
}

// record keeps a console message; it runs on Playwright's goroutine.
func (b *Browser) record(line string) {
	b.consoleMu.Lock()
	defer b.consoleMu.Unlock()
	b.console = append(b.console, line)
	if len(b.console) > maxConsole {
		b.console = b.console[len(b.console)-maxConsole:]
	}
}

// takeConsole returns the console messages kept, and forgets them.
func (b *Browser) takeConsole() []string {
	b.consoleMu.Lock()
	defer b.consoleMu.Unlock()
	lines := b.console
	b.console = nil
	return lines
}

func (b *Browser) consoleCount() int {
	b.consoleMu.Lock()
	defer b.consoleMu.Unlock()
	return len(b.console)
}

func (b *Browser) install(ctx context.Context) error {
	if b.deps.Approver == nil || !b.deps.Approver.HasUI() {
		return errors.New("browser: Playwright and Chromium are not installed, and nobody is there to agree to download them")
	}
	answer, ok := b.deps.Approver.Select(risk.With(ctx, risk.Medium), fmt.Sprintf("The browser tool needs Playwright's driver and Chromium's headless shell, about 200 MB, downloaded once into %s and the Playwright cache. Download them?", b.deps.Dir), []string{optionDownload, optionNo})
	if !ok || answer != optionDownload {
		return errors.New("browser: the user did not agree to download Playwright and Chromium; do without the browser")
	}
	if err := playwright.Install(b.options()); err != nil {
		return fmt.Errorf("browser: download Playwright and Chromium: %w", err)
	}
	return nil
}

func (b *Browser) act(ctx context.Context, action, address, ref, text, key string, values []string, submit bool) (string, error) {
	page := b.page
	var err error
	switch action {
	case "open":
		if err = checkURL(address); err == nil {
			_, err = page.Goto(address, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateLoad})
		}
	case "snapshot":
		return b.snapshot(ref, true)
	case "click":
		err = b.locate(ref).Click()
	case "fill":
		if err = b.locate(ref).Fill(text); err == nil && submit {
			err = b.locate(ref).Press("Enter")
		}
	case "select":
		_, err = b.locate(ref).SelectOption(playwright.SelectOptionValues{Values: &values})
	case "press":
		if ref == "" {
			err = page.Keyboard().Press(key)
		} else {
			err = b.locate(ref).Press(key)
		}
	case "wait":
		err = page.GetByText(text).First().WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(float64(maxWait.Milliseconds()))})
	case "back":
		_, err = page.GoBack()
	case "console":
		lines := b.takeConsole()
		if len(lines) == 0 {
			return "No console messages.", nil
		}
		return strings.Join(lines, "\n"), nil
	default:
		return "", fmt.Errorf("browser: unknown action %q", action)
	}
	if err != nil {
		return "", fmt.Errorf("browser: %s: %w", action, err)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return b.snapshot("", action == "open" || action == "back")
}

func (b *Browser) locate(ref string) playwright.Locator {
	return b.page.Locator("aria-ref=" + strings.TrimPrefix(strings.TrimSpace(ref), "ref="))
}

func checkURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http and https URLs open, not %q", address)
	}
	return nil
}

// snapshot is the page as the model reads it: whole, or after an action
// only the lines that changed since the last snapshot, as refs stay the
// same for the same elements. ref narrows it to one element's part.
func (b *Browser) snapshot(ref string, whole bool) (string, error) {
	title, err := b.page.Title()
	if err != nil {
		return "", err
	}
	root := b.page.Locator("body")
	if ref != "" {
		root = b.locate(ref)
	}
	tree, err := root.AriaSnapshot(playwright.LocatorAriaSnapshotOptions{Mode: playwright.AriaSnapshotModeAi})
	if err != nil {
		return "", fmt.Errorf("browser: snapshot: %w", err)
	}
	tree = trim(tree)
	address := b.page.URL()
	header := fmt.Sprintf("Page: %s\nURL: %s\n", title, address)
	if n := b.consoleCount(); n > 0 {
		header += fmt.Sprintf("%d console messages; read them with action console.\n", n)
	}
	if ref != "" {
		return header + clip(tree), nil
	}
	previous, sameURL := b.last, b.lastURL == address
	b.last, b.lastURL = tree, address
	if whole || !sameURL || previous == "" {
		return header + clip(tree), nil
	}
	added, removed := changes(previous, tree)
	switch {
	case added == "" && removed == 0:
		return header + "The page did not change.", nil
	case len(added) > len(tree)/2:
		return header + clip(tree), nil
	}
	text := header + "Changed since the last snapshot"
	if removed > 0 {
		text += fmt.Sprintf(" (%d lines gone)", removed)
	}
	return text + ":\n" + clip(added), nil
}

// trim drops what costs tokens and tells the model nothing it acts on.
func trim(tree string) string {
	return strings.NewReplacer(" [cursor=pointer]", "", " [active]", "").Replace(tree)
}

// changes are the lines of next that previous does not have, and how many
// of previous's lines next does not have.
func changes(previous, next string) (string, int) {
	seen := map[string]int{}
	for line := range strings.SplitSeq(previous, "\n") {
		seen[line]++
	}
	var added []string
	for line := range strings.SplitSeq(next, "\n") {
		if seen[line] > 0 {
			seen[line]--
			continue
		}
		added = append(added, line)
	}
	removed := 0
	for _, n := range seen {
		removed += n
	}
	return strings.Join(added, "\n"), removed
}

// clip cuts text to maxSnapshot bytes on a line boundary.
func clip(tree string) string {
	if len(tree) <= maxSnapshot {
		return tree
	}
	cut := maxSnapshot
	for cut > 0 && tree[cut] != '\n' {
		cut--
	}
	return tree[:cut] + "\n[the rest is cut; snapshot a ref for one part of the page]"
}

// Render draws HTML that a tool made, width by height pixels on a transparent
// page, and returns the PNG. It has a page of its own in which nothing runs
// and nothing loads, so that a drawing from anywhere can be shown.
func (b *Browser) Render(ctx context.Context, html string, width, height int) (data []byte, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.start(ctx); err != nil {
		return nil, err
	}
	isolated, err := b.browser.NewContext(playwright.BrowserNewContextOptions{
		JavaScriptEnabled: playwright.Bool(false),
		Offline:           playwright.Bool(true),
		AcceptDownloads:   playwright.Bool(false),
		Viewport:          &playwright.Size{Width: width, Height: height},
	})
	if err != nil {
		return nil, fmt.Errorf("browser: open a page: %w", err)
	}
	defer func() { err = errors.Join(err, isolated.Close()) }()
	page, err := isolated.NewPage()
	if err != nil {
		return nil, fmt.Errorf("browser: open a page: %w", err)
	}
	if err := page.SetContent(html, playwright.PageSetContentOptions{WaitUntil: playwright.WaitUntilStateLoad}); err != nil {
		return nil, fmt.Errorf("browser: draw: %w", err)
	}
	data, err = page.Screenshot(playwright.PageScreenshotOptions{OmitBackground: playwright.Bool(true)})
	if err != nil {
		return nil, fmt.Errorf("browser: draw: %w", err)
	}
	return data, nil
}

// ScreenshotDir is where a browser with dir as its Deps.Dir saves screenshots.
func ScreenshotDir(dir string) string { return filepath.Join(dir, "screenshots") }

// screenshot is the visible page, or the element ref, as an image for a model that can see, kept
// as a file too. The viewport, not the whole page: a tall page would come
// back too small to read.
func (b *Browser) screenshot(ref string) (string, []llm.Image, error) {
	dir := ScreenshotDir(b.deps.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	b.shots++
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.png", time.Now().UTC().Format("20060102T150405"), b.shots))
	var data []byte
	var err error
	if ref != "" {
		data, err = b.locate(ref).Screenshot(playwright.LocatorScreenshotOptions{Path: playwright.String(path)})
	} else {
		data, err = b.page.Screenshot(playwright.PageScreenshotOptions{Path: playwright.String(path)})
	}
	if err != nil {
		return "", nil, fmt.Errorf("browser: screenshot: %w", err)
	}
	img, err := llm.PrepareImage(data)
	if err != nil {
		return "Saved the screenshot at " + path, nil, nil
	}
	return "The screenshot, saved at " + path + ":", []llm.Image{img}, nil
}
