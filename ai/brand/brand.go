// Package brand holds the product's brand strings, so a rebrand edits
// one file. No other package may hardcode "nib" in their place. A knob
// only one package reads is declared there, built on [EnvPrefix].
package brand

const (
	// Name is the product's user-facing name, and what it calls itself
	// to other programs. To rebrand, change this and EnvPrefix.
	Name = "nib"

	// EnvPrefix is the namespace prefix for the product's environment
	// variables. Must equal strings.ToUpper(Name) + "_".
	EnvPrefix = "NIB_"

	// ConfigDirName is the subdirectory under [os.UserConfigDir] where
	// persisted product config lives (llm.json, OAuth tokens).
	ConfigDirName = Name

	// OAuthOriginator is the originator app name sent to OpenAI during
	// the browser auth flow.
	OAuthOriginator = Name
)
