// Package roq runs RTP over QUIC media senders and receivers for netsim
// simulations.
package roq

const (
	// alpn is the TLS ALPN token for RoQ.
	alpn = "roq-09"
	// flowID is the RoQ flow ID of the media flow.
	flowID = 0
	// payloadType is the RTP payload type of the VP8 media.
	payloadType = 96
	// ssrc is the RTP SSRC of the media stream.
	ssrc = 1
	// clockRate is the RTP clock rate in Hz.
	clockRate = 90000
	// rtpMTU is the maximum size of a marshaled RTP packet in bytes.
	rtpMTU = 1200
)
