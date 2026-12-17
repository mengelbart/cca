module github.com/mengelbart/cca/eval

go 1.27

replace (
	github.com/mengelbart/cca => ../
	github.com/mengelbart/cca/pion => ../pion
	github.com/mengelbart/cca/pion/rtcpfb => ../pion/rtcpfb
)

require (
	github.com/mengelbart/cca v0.0.0-20261212155633-87739702bc95
	github.com/mengelbart/cca/pion v0.0.0-00010101000000-000000000000
	github.com/mengelbart/netsim v0.0.0-20261216165250-3d1b540f4475
	github.com/mengelbart/roq v0.5.1
	github.com/mengelbart/syncodec v0.0.0-20261205152309-f29380c7e911
	github.com/pion/bwe v0.0.0-20261130141513-51d5c2d0b311
	github.com/pion/ice/v4 v4.4.9
	github.com/pion/interceptor v0.1.53
	github.com/pion/rtp v1.10.6
	github.com/pion/transport/v5 v5.1.5
	github.com/pion/webrtc/v4 v4.2.29
	github.com/quic-go/quic-go v0.66.0
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/google/uuid v1.6.0 // indirect
	github.com/mengelbart/cca/pion/rtcpfb v0.0.0 // indirect
	github.com/pion/datachannel v1.6.4 // indirect
	github.com/pion/dtls/v3 v3.1.16 // indirect
	github.com/pion/logging v0.2.4 // indirect
	github.com/pion/mdns/v2 v2.2.2 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.20 // indirect
	github.com/pion/sctp v1.12.1 // indirect
	github.com/pion/sdp/v3 v3.0.20 // indirect
	github.com/pion/srtp/v3 v3.1.3 // indirect
	github.com/pion/stun/v4 v4.0.1 // indirect
	github.com/pion/turn/v5 v5.1.3 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.55.0 // indirect
	golang.org/x/net v0.58.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/time v0.14.0 // indirect
)

replace github.com/quic-go/quic-go => github.com/mengelbart/quic-go v0.7.1-0.20261214162849-3cd862943e52
