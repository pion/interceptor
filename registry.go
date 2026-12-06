// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

import (
	"errors"
	"fmt"
)

// Stage is where a factory sits in the interceptor chain.
type Stage uint8

// Stages from the application toward the network. Interceptors that create packets belong in
// StageFeedback, so that the ones in StageTransport see every packet that is sent.
const (
	StagePlayout Stage = iota
	StageFeedback
	StageTransport
	StageWire
)

// ErrStageOrder means a factory was added after one from a stage closer to the application.
var ErrStageOrder = errors.New("interceptor: factory added out of stage order")

// Registry is a collector for interceptors.
type Registry struct {
	factories []Factory
}

// Add adds a new Interceptor to the registry.
func (r *Registry) Add(f Factory) {
	r.factories = append(r.factories, f)
}

// Build constructs a single Interceptor from a InterceptorRegistry.
func (r *Registry) Build(id string) (Interceptor, error) {
	if len(r.factories) == 0 {
		return &NoOp{}, nil
	}

	interceptors := make([]Interceptor, 0, len(r.factories))
	for n, f := range r.factories {
		if n > 0 && f.Stage() > r.factories[n-1].Stage() {
			return nil, fmt.Errorf("%w: %T after %T", ErrStageOrder, f, r.factories[n-1])
		}

		i, err := f.NewInterceptor(id)
		if err != nil {
			return nil, err
		}

		interceptors = append(interceptors, i)
	}

	return NewChain(interceptors), nil
}
