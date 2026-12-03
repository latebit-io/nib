module github.com/latebit-io/nib/kit

go 1.27

// Sibling requires name real release tags: replace is not inherited, so
// an untagged version here breaks `go get .../nib/kit` for consumers.
// release.yml tags ai, agent, kit together; bump both when kit needs more.
require (
	github.com/a2aproject/a2a-go/v2 v2.9.0
	github.com/latebit-io/nib/agent v0.25.0
	github.com/latebit-io/nib/ai v0.24.0
	github.com/modelcontextprotocol/go-sdk v1.8.0
	golang.org/x/image v0.20.0
	golang.org/x/mod v0.41.0
	golang.org/x/oauth2 v0.35.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/sync v0.23.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/time v0.15.0 // indirect
)

replace (
	github.com/latebit-io/nib/agent => ../agent
	github.com/latebit-io/nib/ai => ../ai
)
