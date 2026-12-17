
package roq

import "github.com/quic-go/quic-go"

// usesPacingRate reports whether c selects a rate-based congestion
// controller whose PacingRate is the target rate.
func usesPacingRate(c *quic.Config) bool {
	return c.CongestionControl != "" && c.CongestionControl != "reno"
}

func pacingRate(s quic.ConnectionStats) uint64 { return s.PacingRate }
