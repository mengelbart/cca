// Package media provides types shared by the media transports.
package media

// ReceiverStats summarizes received RTP traffic.
type ReceiverStats struct {
	Packets int
	Bytes   int
}
