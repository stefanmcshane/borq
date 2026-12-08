// Package appapi provides the OpenAPI-defined application manager transport.
package appapi

//go:generate python3 ../../zarf/scripts/generate-permissions.py
//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.4.1 --config codegen.yaml openapi.yaml
