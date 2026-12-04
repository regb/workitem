package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlotDriverConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[slot_drivers.directory]\ncommand=[\"/opt/slot-directory\",\"--test\"]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) > 0 || strings.Join(cfg.SlotDrivers["directory"].Command, " ") != "/opt/slot-directory --test" {
		t.Fatal(cfg.SlotDrivers, warnings)
	}
	for _, drivers := range []map[string]SlotDriverConfig{{"host": {Command: []string{"/bin/sh"}}}, {"Bad": {Command: []string{"/bin/sh"}}}, {"directory": {}}, {"directory": {Command: []string{"\x00"}}}} {
		cfg.SlotDrivers = drivers
		if err := Validate(cfg); err == nil {
			t.Fatal("invalid slot driver accepted", drivers)
		}
	}
}
