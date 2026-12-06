// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package mock

import "github.com/pion/interceptor"

// Factory is a mock Factory for testing.
type Factory struct {
	At               interceptor.Stage
	NewInterceptorFn func(id string) (interceptor.Interceptor, error)
}

// NewInterceptor implements Interceptor.
func (f *Factory) NewInterceptor(id string) (interceptor.Interceptor, error) {
	return f.NewInterceptorFn(id)
}

// Stage returns the configured registry stage.
func (f *Factory) Stage() interceptor.Stage { return f.At }
