package diff

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"
)

func TestDiffCopyOnSelect(t *testing.T) {
	conf := t.TempDir()
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	t.Setenv("KITTY_PID", "")
	if utils.ConfigDir() != conf {
		t.Skip("the config directory was already looked up")
	}
	for val, expected := range map[string]bool{
		"clipboard": true, "Clipboard": true, "yes": true, "y": true, "true": true,
		"no": false, "": false, "a1": false,
	} {
		if err := os.WriteFile(filepath.Join(conf, "kitty.conf"), []byte("copy_on_select "+val+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := read_relevant_kitty_opts().Copy_on_select; got != expected {
			t.Errorf("copy_on_select %#v: got %v, expected %v", val, got, expected)
		}
	}
}
