// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

import (
	"slices"
	"sort"

	"github.com/pion/interceptor/internal/chainorder"
)

// Position is a binding position from the network toward the application.
// Its zero value is the application end.
type Position = chainorder.Position

//nolint:gochecknoglobals
var (
	// PositionNetwork is the network end of the chain, before every built-in.
	PositionNetwork = chainorder.Network.Position()
	// PositionApplication is the application end of the chain, after every built-in.
	PositionApplication Position
)

type registration struct {
	factory  Factory
	position Position
}

// Registry is a collector for interceptors.
type Registry struct {
	factories []registration
}

// Add registers f at its declared position.
func (r *Registry) Add(f Factory) {
	position := f.Position()
	index := sort.Search(len(r.factories), func(i int) bool {
		return chainorder.Compare(r.factories[i].position, position) > 0
	})
	r.factories = slices.Insert(r.factories, index, registration{factory: f, position: position})
}

// Build constructs a single Interceptor from a InterceptorRegistry.
func (r *Registry) Build(id string) (Interceptor, error) {
	if len(r.factories) == 0 {
		return &NoOp{}, nil
	}

	interceptors := make([]Interceptor, 0, len(r.factories))
	recoveryIndex := 0
	for _, entry := range r.factories {
		i, err := entry.factory.NewInterceptor(id)
		if err != nil {
			return nil, err
		}

		interceptors = append(interceptors, i)
		// Repaired RTP enters the incoming chain before the NACK generator.
		if chainorder.Compare(entry.position, chainorder.NACKGenerator.Position().Before()) < 0 {
			recoveryIndex++
		}
	}

	return &Chain{interceptors: interceptors, recoveryIndex: recoveryIndex, positioned: true}, nil
}
