package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/pluginstore"
)

// pluginStore opens the store of installed plugins.
func pluginStore() (*pluginstore.Store, error) {
	dir, err := pluginstore.DefaultDir()
	if err != nil {
		return nil, err
	}
	return pluginstore.New(dir, pluginstore.WithFetcher(bundleFetcher{}))
}

// pluginUsage lists what `nib plugin` does.
const pluginUsage = `usage: nib plugin <command>
  list                 show installed plugins, and those Claude Code has that nib has not
  install <source>     install from a path, owner/repo or git URL (enabled, not trusted),
                       <plugin>@<marketplace> from a marketplace you added, or the
                       name of a plugin Claude Code has installed. A plugin written
                       for Claude Code is copied and renamed to nib
  update <id>          fetch the plugin again from where it came
  remove <id>          uninstall
  marketplace add <source>   add a catalog of plugins: a path, owner/repo or git URL
  marketplace list           show the marketplaces you added
  enable|disable <id>  switch a plugin on or off
  trust|untrust <id>   let a plugin's hooks, MCP servers and agents run, or stop them`

// runPlugin is `nib plugin ...`: it manages the installed plugins.
func runPlugin(args []string) error {
	store, err := pluginStore()
	if err != nil {
		return setupErr("plugin store: %v", err)
	}
	if len(args) == 0 {
		return setupErr("%s", pluginUsage)
	}
	command, rest := args[0], args[1:]
	switch command {
	case "list":
		return listPlugins(store)
	case "marketplace":
		return runMarketplace(store, rest)
	}
	if len(rest) != 1 {
		return setupErr("%s", pluginUsage)
	}
	arg := rest[0]
	var done string
	switch command {
	case "install":
		return installPlugin(store, arg)
	case "update":
		return updatePlugin(store, arg)
	case "remove":
		err, done = store.Remove(arg), "removed"
	case "enable":
		err, done = store.SetEnabled(arg, true), "on"
	case "disable":
		err, done = store.SetEnabled(arg, false), "off"
	case "trust":
		err, done = store.SetTrusted(arg, true), "trusted: its hooks, MCP servers and agents run from the next session"
	case "untrust":
		err, done = store.SetTrusted(arg, false), "no longer trusted"
	default:
		return setupErr("%s", pluginUsage)
	}
	if err != nil {
		return setupErr("%v", err)
	}
	fmt.Printf("%s: %s.\n", arg, done)
	return nil
}

// listPlugins prints each installed plugin and its state.
func listPlugins(store *pluginstore.Store) error {
	plugins := store.List()
	defer listClaudePlugins(plugins)
	if len(plugins) == 0 {
		fmt.Println("No plugins are installed. Install one with: nib plugin install <source>")
		return nil
	}
	for _, p := range plugins {
		state := "off"
		if p.Enabled {
			state = "on"
		}
		trust := "not trusted"
		if p.Trusted {
			trust = "trusted"
		}
		fmt.Printf("  %-3s %s  %s, %s\n", state, p.ID, p.Version, trust)
	}
	return nil
}

// listClaudePlugins shows the plugins Claude Code has installed here that
// nib has not: each can be installed by the name shown.
func listClaudePlugins(have []pluginstore.InstalledPlugin) {
	found, err := pluginstore.ClaudePlugins()
	if err != nil {
		warn("Claude Code's plugins", err)
	}
	found = slices.DeleteFunc(found, func(c pluginstore.ClaudePlugin) bool {
		return slices.ContainsFunc(have, func(p pluginstore.InstalledPlugin) bool { return p.Name == c.Name })
	})
	if len(found) == 0 {
		return
	}
	fmt.Println("In Claude Code, not in nib (nib plugin install <name>):")
	for _, c := range found {
		fmt.Printf("      %s  %s\n", c.Ref(), c.Version)
	}
}

// installPlugin installs and enables a plugin; its skills load at once,
// the rest once the person trusts it.
func installPlugin(store *pluginstore.Store, arg string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var p pluginstore.InstalledPlugin
	// <plugin>@<marketplace> names an entry of a catalog added before; an
	// @ elsewhere, as in a git URL, is part of a source.
	name, market, listed := strings.Cut(arg, "@")
	if listed && slices.ContainsFunc(store.ListMarketplaces(), func(m pluginstore.MarketplaceRef) bool { return m.Name == market }) {
		var err error
		if p, err = store.InstallFromMarketplace(ctx, market, name); err != nil {
			return setupErr("install: %v", err)
		}
	} else {
		src, err := pluginstore.InstallSource(arg)
		if err != nil {
			return setupErr("%v", err)
		}
		if p, err = store.Install(ctx, src, pluginstore.InstallOptions{Enabled: true}); err != nil {
			return setupErr("install: %v", err)
		}
	}
	fmt.Printf("Installed %s %s. Its skills load in the next session.\n", p.ID, p.Version)
	if p.Renamed > 0 {
		fmt.Printf("  written for Claude Code: %d mentions of Claude now say %s\n", p.Renamed, brand.Name)
	}
	// What the plugin brings that nib cannot use is said, not dropped.
	report, err := store.ImportReport(p.ID)
	if err != nil {
		warn("plugin import report", err)
	}
	for _, u := range report.Unsupported {
		fmt.Printf("  not used: %s %s: %s\n", u.Kind, u.Name, u.Reason)
	}
	fmt.Printf("Its hooks, MCP servers and agents run code; to allow them: nib plugin trust %s\n", p.ID)
	return nil
}

// updatePlugin fetches a plugin again from its recorded source. Its
// switches and its trust stay: the source is the one that earned it.
func updatePlugin(store *pluginstore.Store, id string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	changed, err := store.Update(ctx, id)
	if err != nil {
		return setupErr("update: %v", err)
	}
	p, _ := store.Get(id) // just updated, so it is there
	if !changed {
		fmt.Printf("%s: already at %s.\n", id, p.Version)
		return nil
	}
	fmt.Printf("%s: updated to %s. It loads in the next session.\n", id, p.Version)
	return nil
}

// runMarketplace is `nib plugin marketplace ...`: catalogs of plugins,
// in Claude Code's marketplace format.
func runMarketplace(store *pluginstore.Store, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "list":
		markets := store.ListMarketplaces()
		if len(markets) == 0 {
			fmt.Println("No marketplaces are added. Add one with: nib plugin marketplace add <source>")
		}
		for _, m := range markets {
			fmt.Printf("  %s  %s\n", m.Name, m.Source)
		}
		return nil
	case len(args) == 2 && args[0] == "add":
		src, err := pluginstore.ParseSource(args[1])
		if err != nil {
			return setupErr("%v", err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		m, err := store.AddMarketplace(ctx, src)
		if err != nil {
			return setupErr("marketplace: %v", err)
		}
		fmt.Printf("Added %s. Install from it with: nib plugin install <plugin>@%s\n", m.Name, m.Name)
		for _, entry := range m.Plugins {
			fmt.Printf("  %s  %s\n", entry.Name, entry.Description)
		}
		return nil
	}
	return setupErr("%s", pluginUsage)
}
