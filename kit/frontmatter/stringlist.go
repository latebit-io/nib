package frontmatter

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// StringList is a frontmatter field: one string or several.
type StringList []string

// UnmarshalYAML implements [yaml.Unmarshaler], accepting a scalar or a
// sequence node.
func (l *StringList) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		if s == "" {
			*l = nil
			return nil
		}
		*l = StringList{s}
		return nil
	case yaml.SequenceNode:
		var ss []string
		if err := value.Decode(&ss); err != nil {
			return err
		}
		*l = ss
		return nil
	default:
		return fmt.Errorf("frontmatter: expected string or list, got yaml kind %d", value.Kind)
	}
}
