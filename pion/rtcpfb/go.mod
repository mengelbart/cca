module github.com/mengelbart/cca/pion/rtcpfb

go 1.24.0

require (
	github.com/mengelbart/cca v0.0.0-20261210115804-117a72f9f8db
	github.com/pion/rtcp v1.2.20
	github.com/pion/rtp v1.10.6
)

require github.com/pion/randutil v0.1.0 // indirect

replace github.com/mengelbart/cca => ../..
