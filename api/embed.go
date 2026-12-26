// Package api embeds the OpenAPI documents so claudam-control can serve them.
package api

import _ "embed"

// Public is the claudam-control public API description (YAML).
//
//go:embed public/openapi.yaml
var Public []byte

// Agent is the agent API description (YAML).
//
//go:embed agent/openapi.yaml
var Agent []byte

// User is the user portal's API description (YAML).
//
//go:embed user/openapi.yaml
var User []byte
