// Package registry creates controllers by name.
package registry

import (
	"sort"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/copa"
	"github.com/mengelbart/cca/gcc"
)

var constructors = map[string]func(cca.Config) cca.Controller{
	"copa": func(cfg cca.Config) cca.Controller { return copa.New(cfg) },
	"gcc":  func(cfg cca.Config) cca.Controller { return gcc.New(cfg) },
}

// New returns a controller for name, or false if name is unknown.
func New(name string, cfg cca.Config) (cca.Controller, bool) {
	f, ok := constructors[name]
	if !ok {
		return nil, false
	}
	return f(cfg), true
}

// Names returns the registered controller names in sorted order.
func Names() []string {
	names := make([]string, 0, len(constructors))
	for n := range constructors {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
