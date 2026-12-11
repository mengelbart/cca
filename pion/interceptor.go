package pion

import (
	"maps"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// ccInterceptor connects a Controller to the packets of a peer connection.
type ccInterceptor struct {
	interceptor.NoOp
	c *Controller
}

// BindLocalStream queues packets and returns without waiting for them to be sent.
func (i *ccInterceptor) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var extID uint8
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == TransportCCURI {
			extID = uint8(e.ID) //nolint:gosec // extension IDs are at most 255
			break
		}
	}
	ssrc := info.SSRC
	c := i.c
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attributes interceptor.Attributes) (int, error) {
		select {
		case <-c.closed:
			return 0, errClosed
		default:
		}
		hdr := header.Clone()
		p := &queuedPacket{
			writer:     writer,
			ssrc:       ssrc,
			twccExtID:  extID,
			header:     &hdr,
			payload:    append([]byte(nil), payload...),
			attributes: maps.Clone(attributes),
		}
		c.mu.Lock()
		ok := c.sender.enqueue(p)
		c.mu.Unlock()
		if !ok {
			return 0, errQueueOverflow
		}
		c.notify()
		return header.MarshalSize() + len(payload) + int(header.PaddingSize), nil
	})
}

// BindRTCPReader converts the TWCC and CCFB reports in incoming RTCP packets
// and passes them to the controller.
func (i *ccInterceptor) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, a, err := reader.Read(b, a)
		if err != nil {
			return n, a, err
		}
		pkts, err := rtcp.Unmarshal(b[:n])
		if err != nil {
			return n, a, nil //nolint:nilerr // other readers report malformed packets
		}
		i.c.onRTCP(pkts)
		return n, a, nil
	})
}

// UnbindLocalStream drops the queued packets of the stream.
func (i *ccInterceptor) UnbindLocalStream(info *interceptor.StreamInfo) {
	i.c.mu.Lock()
	i.c.sender.dropStream(info.SSRC)
	i.c.mu.Unlock()
}

// Close stops the send loop. Queued packets are dropped.
func (i *ccInterceptor) Close() error {
	i.c.close()
	return nil
}
