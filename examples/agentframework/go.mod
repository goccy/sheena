module github.com/goccy/sheena/examples/agentframework

go 1.25.0

replace github.com/goccy/sheena => ../..

require (
	github.com/goccy/sheena v0.0.0
	github.com/openai/openai-go/v3 v3.41.1
)

require github.com/goccy/sh/v3 v3.13.5 // indirect

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/microsoft/agent-framework-go v0.0.0-20260710122455-75d0a647f739
	github.com/tidwall/gjson v1.18.0 // indirect
	github.com/tidwall/match v1.2.0 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	golang.org/x/sys v0.45.0 // indirect
	golang.org/x/term v0.43.0 // indirect
)
