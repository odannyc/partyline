// Package partyline hosts an architecture test that enforces the onion import
// rule at compile/test time. It is intentionally a thin, dependency-free check
// using go/packages-free static inspection via the `go/build` toolchain so it
// runs under a plain `go test ./...`.
//
// Rule (dependencies point inward):
//
//	server -> partyline/services -> partyline/store -> partyline/models
//
// and in particular partyline/store MUST NOT import the server package, nor may
// any inner layer import an outer one.
package partyline

import (
	"go/build"
	"path"
	"strings"
	"testing"
)

const modulePath = "github.com/odannyc/partyline"

// forbiddenImports maps an inner package to the set of outer packages it must
// never import. "point inward" means inner layers cannot reach outward.
var forbiddenImports = map[string][]string{
	// store is the innermost service-facing boundary: it may use models only.
	"partyline/store": {
		"partyline/services",
		"server",
		"cmd/server",
	},
	// models is the core: it imports nothing else in the module.
	"partyline/models": {
		"partyline/store",
		"partyline/services",
		"server",
		"cmd/server",
	},
	// services may use store + models, but never the server/http layer.
	"partyline/services": {
		"server",
		"cmd/server",
	},
}

func TestOnionImportRule(t *testing.T) {
	for pkgRel, banned := range forbiddenImports {
		imports := importsOf(t, pkgRel)
		for _, imp := range imports {
			for _, b := range banned {
				bannedFull := path.Join(modulePath, b)
				if imp == bannedFull || strings.HasPrefix(imp, bannedFull+"/") {
					t.Errorf("onion violation: %s imports %s (outer layer); dependencies must point inward", pkgRel, imp)
				}
			}
		}
	}
}

// importsOf returns every import of the package (and its _test files excluded)
// at the given module-relative path.
func importsOf(t *testing.T, pkgRel string) []string {
	t.Helper()
	full := path.Join(modulePath, pkgRel)
	pkg, err := build.Import(full, "", 0)
	if err != nil {
		t.Fatalf("could not import %s: %v", full, err)
	}
	return pkg.Imports
}
