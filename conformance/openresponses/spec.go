// Package openresponses holds the Open Responses specification's OpenAPI
// document and the schemas a client's traffic is checked against. The
// checks themselves are this package's tests.
package openresponses

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Release is the specification release the document is.
const Release = "2026-04-24"

// document is https://www.openresponses.org/openapi/2026-04-24/openapi.json
// (Apache-2.0), unchanged. A later release comes in as a new file.
//
//go:embed openapi-2026-04-24.json
var document []byte

// refPrefix is how a fragment names a component schema once [local]
// has pointed it at $defs.
const refPrefix = "#/$defs/"

// Spec is the document, read once: its component schemas and what the
// POST /responses operation takes and streams back.
type Spec struct {
	defs    map[string]json.RawMessage
	request string            // the request body's component schema
	events  map[string]string // event type to its component schema
}

// operation is the part of the document a client's traffic is held to.
type operation struct {
	RequestBody struct {
		Content map[string]media `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]media `json:"content"`
	} `json:"responses"`
}

type media struct {
	Schema struct {
		Ref   string `json:"$ref"`
		OneOf []struct {
			Ref string `json:"$ref"`
		} `json:"oneOf"`
	} `json:"schema"`
}

// Load reads the embedded document.
func Load() (*Spec, error) {
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]struct {
			Post operation `json:"post"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	// References point under components in the document, and under
	// $defs where a schema is resolved.
	if err := json.Unmarshal(bytes.ReplaceAll(document, []byte(`"#/components/schemas/`), []byte(`"`+refPrefix)), &doc); err != nil {
		return nil, fmt.Errorf("read the OpenAPI document: %w", err)
	}
	if doc.Info.Version != Release {
		return nil, fmt.Errorf("the document is release %q, not %s", doc.Info.Version, Release)
	}
	create := doc.Paths["/responses"].Post
	spec := &Spec{
		defs:    doc.Components.Schemas,
		request: strings.TrimPrefix(create.RequestBody.Content["application/json"].Schema.Ref, refPrefix),
		events:  map[string]string{},
	}
	if _, ok := spec.defs[spec.request]; !ok {
		return nil, fmt.Errorf("the document has no request body schema for POST /responses")
	}
	for _, event := range create.Responses["200"].Content["text/event-stream"].Schema.OneOf {
		name := strings.TrimPrefix(event.Ref, refPrefix)
		var schema struct {
			Properties struct {
				Type struct {
					Enum []string `json:"enum"`
				} `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(spec.defs[name], &schema); err != nil {
			return nil, fmt.Errorf("read the event schema %s: %w", name, err)
		}
		if len(schema.Properties.Type.Enum) != 1 {
			return nil, fmt.Errorf("the event schema %s does not name one event type", name)
		}
		spec.events[schema.Properties.Type.Enum[0]] = name
	}
	if len(spec.events) == 0 {
		return nil, fmt.Errorf("the document has no stream events for POST /responses")
	}
	return spec, nil
}

// Request is the schema of a POST /responses body.
func (s *Spec) Request() (*jsonschema.Resolved, error) { return s.resolve(s.request) }

// Event is the schema of the stream event of the given type.
func (s *Spec) Event(eventType string) (*jsonschema.Resolved, error) {
	name, ok := s.events[eventType]
	if !ok {
		return nil, fmt.Errorf("the specification has no stream event %q", eventType)
	}
	return s.resolve(name)
}

// EventTypes are the stream events the specification defines, sorted.
func (s *Spec) EventTypes() []string { return slices.Sorted(maps.Keys(s.events)) }

// resolve readies a component schema for validation, with the others
// beside it for its references.
func (s *Spec) resolve(name string) (*jsonschema.Resolved, error) {
	schema := jsonschema.Schema{Ref: refPrefix + name, Defs: map[string]*jsonschema.Schema{}}
	for def, raw := range s.defs {
		schema.Defs[def] = &jsonschema.Schema{}
		if err := json.Unmarshal(raw, schema.Defs[def]); err != nil {
			return nil, fmt.Errorf("read the component schema %s: %w", def, err)
		}
	}
	return schema.Resolve(nil)
}

// RequestFields are the fields the specification gives a request body,
// sorted. The schema allows others, so a field it does not know passes
// validation: a caller holds what it sends to this list as well.
func (s *Spec) RequestFields() ([]string, error) {
	var body struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(s.defs[s.request], &body); err != nil {
		return nil, fmt.Errorf("read the request schema: %w", err)
	}
	if len(body.Properties) == 0 {
		return nil, fmt.Errorf("the request schema %s names no fields", s.request)
	}
	return slices.Sorted(maps.Keys(body.Properties)), nil
}
