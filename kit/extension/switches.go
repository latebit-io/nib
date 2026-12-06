package extension

import (
	"fmt"
	"slices"

	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// maxSwitchesBytes caps the configuration file's size.
const maxSwitchesBytes = 64 << 10

// Switches is one level's choice of extensions.
type Switches struct {
	// Enable switches extensions on, by name.
	Enable []string `json:"enable"`
	// Disable switches extensions off, by name.
	Disable []string `json:"disable"`
}

// Then returns s with next applied on top.
func (s Switches) Then(next Switches) Switches {
	drop := func(names, taken []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(taken, n) })
	}
	return Switches{
		Enable:  append(drop(s.Enable, next.Disable), next.Enable...),
		Disable: append(drop(s.Disable, next.Enable), next.Disable...),
	}
}

// DefaultSwitchesPath returns where a binary keeps the person's choices.
func DefaultSwitchesPath() (string, error) {
	path, err := userconfig.Path("extensions.json")
	if err != nil {
		return "", fmt.Errorf("extension: %w", err)
	}
	return path, nil
}

// LoadSwitches reads the switches in a configuration file.
func LoadSwitches(path string) (Switches, error) {
	var s Switches
	if _, err := filecap.ReadJSON(path, maxSwitchesBytes, "extension config", &s); err != nil {
		return Switches{}, fmt.Errorf("extension: %w", err)
	}
	return s, nil
}
