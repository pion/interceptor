// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package jitterbuffer

import (
	"github.com/pion/interceptor"
	"github.com/pion/logging"
)

// ReceiverInterceptorOption can be used to configure ReceiverInterceptor.
type ReceiverInterceptorOption func(d *ReceiverInterceptor) error

// Log sets a logger for the interceptor.
func Log(log logging.LeveledLogger) ReceiverInterceptorOption {
	return func(d *ReceiverInterceptor) error {
		d.log = log

		return nil
	}
}

// WithLoggerFactory sets a logger factory for the interceptor.
func WithLoggerFactory(loggerFactory logging.LoggerFactory) ReceiverInterceptorOption {
	return func(d *ReceiverInterceptor) error {
		d.loggerFactory = loggerFactory

		return nil
	}
}

// WithBufferOptions configures JitterBuffers created for each remote stream.
func WithBufferOptions(opts ...Option) ReceiverInterceptorOption {
	return func(d *ReceiverInterceptor) error {
		d.bufferOptions = append(d.bufferOptions, opts...)

		return nil
	}
}

// WithTargetBitrate sizes each remote stream's buffer from its own bitrate.
// register is called once per stream as it is bound, with a set function that
// calls SetTargetBitrate on that stream's buffer. Keep set and call it whenever
// the stream's bitrate changes, for example when the network moves the
// subscription to another simulcast or SVC layer. set is safe to call from any
// goroutine, including within register, and does nothing once the stream is
// unbound.
//
// The buffers use dynamic mode (see WithDynamicLength), with the default
// configuration unless WithBufferOptions sets one.
func WithTargetBitrate(register func(info *interceptor.StreamInfo, set func(bps int))) ReceiverInterceptorOption {
	return func(d *ReceiverInterceptor) error {
		d.registerBitrate = register

		return nil
	}
}
