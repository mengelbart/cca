package roq

import (
	"context"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlogwriter"
)

// observeEvents wraps the tracer inner, which may be nil, so that observe is
// called with every qlog event of the connection.
func observeEvents(observe func(qlogwriter.Event),
	inner func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace,
) func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace {
	return func(ctx context.Context, isClient bool, connID quic.ConnectionID) qlogwriter.Trace {
		var t qlogwriter.Trace
		if inner != nil {
			t = inner(ctx, isClient, connID)
		}
		return observedTrace{inner: t, observe: observe}
	}
}

type observedTrace struct {
	inner   qlogwriter.Trace
	observe func(qlogwriter.Event)
}

func (t observedTrace) AddProducer() qlogwriter.Recorder {
	r := observedRecorder{observe: t.observe}
	if t.inner != nil {
		r.inner = t.inner.AddProducer()
	}
	return r
}

type observedRecorder struct {
	inner   qlogwriter.Recorder
	observe func(qlogwriter.Event)
}

func (r observedRecorder) RecordEvent(e qlogwriter.Event) {
	r.observe(e)
	if r.inner != nil {
		r.inner.RecordEvent(e)
	}
}

func (r observedRecorder) Close() error {
	if r.inner != nil {
		return r.inner.Close()
	}
	return nil
}
