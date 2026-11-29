package nib

import (
	"fmt"
	"path/filepath"

	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/command/loader"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// loadCommands reads the markdown slash commands: the project's, the
// person's own and each enabled plugin's. They are prompt templates and
// cannot change the session, so an untrusted plugin's load too.
func loadCommands(root string, plugins installed) ([]command.Command, []error) {
	var cmds []command.Command
	var errs []error
	load := func(dir string, kind command.SourceKind) {
		loaded, err := loader.LoadDir(dir, kind)
		if err != nil {
			errs = append(errs, err)
		}
		cmds = append(cmds, loaded...)
	}
	load(filepath.Join(root, ".project", "commands"), command.SourceProject)
	if dir, err := userconfig.Path("commands"); err == nil {
		load(dir, command.SourceGlobal)
	} else {
		errs = append(errs, fmt.Errorf("your own slash commands not loaded: %w", err))
	}
	for _, p := range plugins.active {
		load(p.CommandsDir, command.SourcePlugin)
	}
	return cmds, errs
}
