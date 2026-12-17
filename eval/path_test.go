package eval

import (
	"time"

	"github.com/mengelbart/netsim"
	"github.com/mengelbart/netsim/codel"
	"github.com/mengelbart/netsim/delay"
	"github.com/mengelbart/netsim/ratelimit"
)

type pathFactory func() []netsim.Node

func pathFactoryFunc(owd time.Duration, bandwidth float64, burst, queueSize int, headDrop bool) pathFactory {
	return func() []netsim.Node {
		nodes := []netsim.Node{}
		if bandwidth > 0 {
			nodes = append(nodes,
				netsim.NewQueueNode(ratelimit.NewQueue(bandwidth, burst, queueSize, headDrop)),
			)
		}
		if owd > 0 {
			nodes = append(nodes, netsim.NewQueueNode(delay.NewQueue(owd)))
		}
		return nodes
	}
}

func codelPathFactoryFunc(owd time.Duration, bandwidth float64, burst, queueSize int, opts ...codel.Option) pathFactory {
	return func() []netsim.Node {
		return []netsim.Node{
			netsim.NewQueueNode(codel.NewQueue(bandwidth, burst, queueSize, opts...)),
			netsim.NewQueueNode(delay.NewQueue(owd)),
		}
	}
}
