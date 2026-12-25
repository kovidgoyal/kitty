// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package themes

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestThemeCollections(t *testing.T) {
	for fname, expected := range map[string]string{
		"moose":    "Moose",
		"mooseCat": "Moose Cat",
		"a_bC":     "A B C",
	} {
		actual := ThemeNameFromFileName(fname)
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Unexpected theme name for %s:\n%s", fname, diff)
		}
	}

	tdir := t.TempDir()

	pt := func(expected ThemeMetadata, lines ...string) {
		if err := os.WriteFile(filepath.Join(tdir, "temp.conf"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		actual, _, err := ParseThemeMetadata(filepath.Join(tdir, "temp.conf"))
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(&expected, actual); diff != "" {
			t.Fatalf("Failed to parse:\n%s\n\n%s", strings.Join(lines, "\n"), diff)
		}
	}
	pt(ThemeMetadata{Name: "XYZ", Blurb: "a b", Author: "A", Is_dark: true, Num_settings: 2},
		"# some crap", " ", "## ", "## author: A", "## name: XYZ", "## blurb: a", "## b", "", "color red", "background black", "include inc.conf")
	if err := os.WriteFile(filepath.Join(tdir, "inc.conf"), []byte("background white"), 0o600); err != nil {
		t.Fatal(err)
	}
	pt(ThemeMetadata{Name: "XYZ", Blurb: "a b", Author: "A", Num_settings: 2},
		"# some crap", " ", "## ", "## author: A", "## name: XYZ", "## blurb: a", "## b", "", "color red", "background black", "include inc.conf")

	buf := bytes.Buffer{}
	zw := zip.NewWriter(&buf)
	fw, _ := zw.Create("x/themes.json")
	if _, err := fw.Write([]byte(`[
    {
        "author": "X Y",
        "blurb": "A dark color scheme for the kitty terminal.",
        "file": "themes/Alabaster_Dark.conf",
        "is_dark": true,
        "license": "MIT",
        "name": "Alabaster Dark",
        "num_settings": 30,
        "upstream": "https://xxx.com"
    },
	{
		"name": "Empty", "file": "empty.conf"
	},
	{
		"name": "Tabs", "file": "tabs.conf"
	}
	]`)); err != nil {
		t.Fatal(err)
	}
	fw, _ = zw.Create("x/empty.conf")
	if _, err := fw.Write([]byte("empty")); err != nil {
		t.Fatal(err)
	}
	// key and value separated by tabs and runs of whitespace, as some themes
	// in the collection do
	tabs_conf := "## name: Tabs\nbackground\t\t#eeeeee\nforeground \t #444444\n\tcursor\t#ff0000 \n" +
		"color1 red\nselection_background    #aaaaaa\n# color2\tblue\nurl_color\n"
	fw, _ = zw.Create("x/tabs.conf")
	if _, err := fw.Write([]byte(tabs_conf)); err != nil {
		t.Fatal(err)
	}
	fw, _ = zw.Create("x/themes/Alabaster_Dark.conf")
	if _, err := fw.Write([]byte("alabaster")); err != nil {
		t.Fatal(err)
	}
	zw.Close()

	received_etag := ""
	request_count := 0
	send_count := 0
	check_etag := true
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request_count++
		received_etag = r.Header.Get("If-None-Match")
		if check_etag && received_etag == `"xxx"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		send_count++
		w.Header().Add("ETag", `"xxx"`)
		w.Write(buf.Bytes())
	}))
	defer ts.Close()

	if _, err := fetch_cached("test", ts.URL, tdir, 0); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(filepath.Join(tdir, "test.zip"))
	if err != nil {
		t.Fatal(err)
	}
	var jm JSONMetadata
	err = json.Unmarshal([]byte(r.Comment), &jm)
	if err != nil {
		t.Fatal(err)
	}
	if jm.Etag != `"xxx"` {
		t.Fatalf("Unexpected ETag: %#v", jm.Etag)
	}
	_, err = fetch_cached("test", ts.URL, tdir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if request_count != 1 {
		t.Fatalf("Cached zip file was not used: %d", request_count)
	}
	_, err = fetch_cached("test", ts.URL, tdir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if request_count != 2 {
		t.Fatalf("Cached zip file was incorrectly used: %d", request_count)
	}
	if received_etag != `"xxx"` {
		t.Fatalf("Got invalid ETag: %#v", received_etag)
	}
	if send_count != 1 {
		t.Fatalf("Cached zip file was incorrectly re-downloaded: %d", send_count)
	}
	check_etag = false
	_, err = fetch_cached("test", ts.URL, tdir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if send_count != 2 {
		t.Fatalf("Cached zip file was incorrectly not re-downloaded. %d", send_count)
	}
	coll := Themes{name_map: map[string]*Theme{}}
	closer, err := coll.add_from_zip_file(filepath.Join(tdir, "test.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	if code, err := coll.ThemeByName("Empty").load_code(); code != "empty" {
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("failed to load code for empty theme")
	}
	if code, err := coll.ThemeByName("Alabaster Dark").load_code(); code != "alabaster" {
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("failed to load code for alabaster theme")
	}
	settings, err := coll.ThemeByName("Tabs").Settings()
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{
		"background": "#eeeeee", "foreground": "#444444", "cursor": "#ff0000", "color1": "red", "selection_background": "#aaaaaa"}
	if diff := cmp.Diff(expected, settings); diff != "" {
		t.Fatalf("Incorrect settings for theme from zip file:\n%s", diff)
	}
	// the same as when the file is a user defined theme
	if err := os.WriteFile(filepath.Join(tdir, "tabs.conf"), []byte(tabs_conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ut, err := (&Themes{name_map: map[string]*Theme{}}).AddFromFile(filepath.Join(tdir, "tabs.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(ut.settings, settings); diff != "" {
		t.Fatalf("Theme from zip file parsed differently from user defined theme:\n%s", diff)
	}
	raw, err := coll.ThemeByName("Tabs").AsEscapeCodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"\x1b]10;#444444\x1b\\", "\x1b]11;#eeeeee\x1b\\"} {
		if !strings.Contains(raw, q) {
			t.Fatalf("%#v not found in %#v", q, raw)
		}
	}
}

func TestColorSettingsAsEscapeCodes(t *testing.T) {
	ans := ColorSettingsAsEscapeCodes(map[string]string{"color1": "#ff0000", "color17": "#00ff00"})
	for _, q := range []string{";1;#ff0000;", ";17;#00ff00;", ";16;#000000;", ";255;#eeeeee\x1b\\"} {
		if !strings.Contains(ans, q) {
			t.Fatalf("%#v not found in %#v", q, ans)
		}
	}
	if strings.Contains(ans, ";16;#ffffff") {
		t.Fatalf("Unset color 16 was set to white: %#v", ans)
	}
	_, osc21, found := strings.Cut(ans, "\x1b]21;")
	if !found {
		t.Fatalf("No OSC 21 in %#v", ans)
	}
	if !strings.HasPrefix(osc21, "16=;18=;") || !strings.HasSuffix(osc21, ";255=\x1b\\") || strings.Contains(osc21, ";17=") {
		t.Fatalf("Incorrect OSC 21: %#v", osc21)
	}
}

func TestColorSettingsAsSpec(t *testing.T) {
	settings := map[string]string{"color1": "#ff0000", "color17": "#00ff00", "background": "#010203", "cursor": "", "foreground": "invalid"}
	ans := ColorSettingsAsSpec(settings)
	expected := map[string]any{"background": uint32(0x010203), "color1": uint32(0xff0000), "color17": uint32(0x00ff00), "color16": nil, "color255": nil}
	for k, v := range expected {
		if actual, found := ans[k]; !found || actual != v {
			t.Fatalf("Incorrect value for %s: %#v != %#v", k, actual, v)
		}
	}
	// colors reset to their configured value by the escape codes are not present
	for _, k := range []string{"cursor", "foreground"} {
		if _, found := ans[k]; found {
			t.Fatalf("%s should not be present in %#v", k, ans)
		}
	}
	// colors not specified by the theme get the same defaults as with escape codes
	if ans["selection_background"] != uint32(0xfffacd) || ans["color0"] != uint32(0) || len(ans) != 256+3 {
		t.Fatalf("Incorrect default colors in: %#v", ans)
	}
	if codes := ColorSettingsAsEscapeCodes(settings); !strings.Contains(codes, "\x1b]11;#010203\x1b\\") || !strings.Contains(codes, "\x1b]112\x1b\\") ||
		!strings.Contains(codes, "\x1b]4;0;#000000;") {
		t.Fatalf("Escape codes not consistent with spec: %#v", codes)
	}
}

func TestApplySearch(t *testing.T) {
	for q, expected := range map[string][]string{
		"ros":  {"[R][o][s]é Pine"},
		"rosé": {"[R][o][s][é] Pine"},
		"é":    {"Ros[é] Pine"},
		"日本":   {"[日][本] Theme"},
	} {
		themes := Themes{name_map: map[string]*Theme{"Rosé Pine": {}, "Dracula": {}, "日本 Theme": {}}}
		themes.create_index_map()
		if diff := cmp.Diff(expected, themes.ApplySearch(q, "[", "]")); diff != "" {
			t.Fatalf("Unexpected result for search: %#v\n%s", q, diff)
		}
	}
}

func TestSaveInConf(t *testing.T) {
	config_dir := t.TempDir()
	other_dir := t.TempDir()
	theme := &Theme{metadata: &ThemeMetadata{Name: "Red"}, code: "background red"}
	// kitty resolves includes relative to the directory of the including file
	// so current-theme.conf must be next to the file that includes it
	for config_file_name, theme_dir := range map[string]string{
		"kitty.conf":         config_dir,
		"conf.d/themes.conf": filepath.Join(config_dir, "conf.d"),
		filepath.Join(other_dir, "x", "themes.conf"): filepath.Join(other_dir, "x"),
	} {
		if err := os.MkdirAll(theme_dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := theme.SaveInConf(config_dir, "none", config_file_name); err != nil {
			t.Fatal(err)
		}
		confpath := config_file_name
		if !filepath.IsAbs(confpath) {
			confpath = filepath.Join(config_dir, confpath)
		}
		if raw, err := os.ReadFile(confpath); err != nil || !strings.Contains(string(raw), "\ninclude current-theme.conf\n") {
			t.Fatalf("%s does not include current-theme.conf: %v", confpath, err)
		}
		if raw, err := os.ReadFile(filepath.Join(theme_dir, "current-theme.conf")); err != nil || string(raw) != "background red" {
			t.Fatalf("current-theme.conf not written next to %s: %v", config_file_name, err)
		}
	}
}

func TestSaveThemeErrors(t *testing.T) {
	theme := &Theme{metadata: &ThemeMetadata{Name: "Red"}, code: "background red"}
	tdir := t.TempDir()
	missing := filepath.Join(tdir, "missing", "dir")
	if err := theme.SaveInDir(missing); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(missing, "Red.conf")); err != nil || string(raw) != "background red" {
		t.Fatalf("Theme not saved in a missing directory: %v", err)
	}

	// Directories where the files should be, so that writing fails even as root
	for _, name := range []string{"Red.conf", "kitty.conf"} {
		if err := os.Mkdir(filepath.Join(tdir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	check := func(err error, path string) {
		t.Helper()
		if err == nil {
			t.Fatalf("No error when saving to %s", path)
		}
		if msg := err.Error(); !strings.Contains(msg, "Failed to save "+path+": ") || strings.Contains(msg, "atomic-write") {
			t.Fatalf("Unexpected error message: %s", msg)
		}
	}
	check(theme.SaveInDir(tdir), filepath.Join(tdir, "Red.conf"))
	not_a_dir := filepath.Join(missing, "Red.conf")
	check(theme.SaveInFile(not_a_dir, "x.conf"), filepath.Join(not_a_dir, "x.conf"))
	err := theme.SaveInConf(tdir, "none", "kitty.conf")
	check(err, filepath.Join(tdir, "kitty.conf"))
	if !strings.Contains(err.Error(), "was written to "+filepath.Join(tdir, "current-theme.conf")) {
		t.Fatalf("Partial save not reported: %s", err)
	}
}
