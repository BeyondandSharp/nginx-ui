package upstream

import (
	"maps"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
)

// MaxTimeout and MaxConcurrentWorker are kept here for callers that used the
// upstream package constants before the probe logic moved to the leaf package.
const MaxTimeout = probe.MaxTimeout
const MaxConcurrentWorker = probe.MaxConcurrentWorker

// Status is the probe result of one upstream socket.
type Status = probe.Status

// Prober overrides how upstream targets are probed.
//
// The slot defaults to nil and only internal/demo fills it, so a production
// binary always dials for real. A demo instance has no reachable backends and
// no business making outbound connections, which on a metered host is also
// billed egress.
type Prober interface {
	// Probe returns a status per socket. Returning no entry for a socket means
	// "no opinion": the caller falls back to a real dial.
	Probe(sockets []string) map[string]*Status
}

var prober Prober

// SetProber installs a probe override. Call once, at boot.
func SetProber(p Prober) {
	prober = p
}

func AvailabilityTest(body []string) (result map[string]*Status) {
	if p := prober; p != nil {
		if fabricated := p.Probe(body); fabricated != nil {
			result = make(map[string]*Status, len(body))
			var remaining []string
			for _, socket := range body {
				if status, ok := fabricated[socket]; ok {
					result[socket] = status
					continue
				}
				remaining = append(remaining, socket)
			}
			// Anything the override declined still gets a real dial, so an
			// override can never silently answer for a target it does not know.
			maps.Copy(result, realAvailabilityTest(remaining))
			return result
		}
	}

	return realAvailabilityTest(body)
}

// AvailabilityTestTargets probes parsed upstream targets using the transport
// implied by their pass directive. HTTPS and gRPCS targets complete a TLS
// handshake so the peer does not report a truncated handshake as an error.
func AvailabilityTestTargets(targets []ProxyTarget) (result map[string]*Status) {
	targetsBySocket := make(map[string]ProxyTarget, len(targets))
	for _, target := range targets {
		socket := formatSocketAddress(target.Host, target.Port)
		if existing, ok := targetsBySocket[socket]; ok {
			existing.Scheme = mergeProbeScheme(existing.Scheme, target.Scheme)
			targetsBySocket[socket] = existing
			continue
		}
		targetsBySocket[socket] = target
	}

	result = make(map[string]*Status, len(targetsBySocket))
	remaining := make(map[string]ProxyTarget, len(targetsBySocket))
	for socket, target := range targetsBySocket {
		remaining[socket] = target
	}

	if p := prober; p != nil {
		sockets := make([]string, 0, len(targetsBySocket))
		for socket := range targetsBySocket {
			sockets = append(sockets, socket)
		}
		for socket, status := range p.Probe(sockets) {
			if _, ok := targetsBySocket[socket]; !ok {
				continue
			}
			result[socket] = status
			delete(remaining, socket)
		}
	}

	plainSockets := make([]string, 0, len(remaining))
	secureTargets := make([]ProxyTarget, 0, len(remaining))
	for socket, target := range remaining {
		if isTLSProbeScheme(target.Scheme) {
			secureTargets = append(secureTargets, target)
			continue
		}
		plainSockets = append(plainSockets, socket)
	}

	maps.Copy(result, realAvailabilityTest(plainSockets))
	maps.Copy(result, realTLSAvailabilityTest(secureTargets))
	return result
}

func realAvailabilityTest(body []string) map[string]*Status {
	return probe.Plain(body)
}

func realTLSAvailabilityTest(targets []ProxyTarget) map[string]*Status {
	targetsForProbe := make([]probe.Target, 0, len(targets))
	for _, target := range targets {
		targetsForProbe = append(targetsForProbe, probe.Target{Host: target.Host, Port: target.Port})
	}
	return probe.TLS(targetsForProbe)
}

// testTCPLatency and testUnixSocketLatency are kept as the single-socket
// primitives the package tests drive directly.
func testTCPLatency(wg *sync.WaitGroup, socket string, status *Status) {
	defer wg.Done()
	if latency, ok := probe.TCP(socket); ok {
		status.Online = true
		status.Latency = latency
	}
}

func testUnixSocketLatency(wg *sync.WaitGroup, socket string, status *Status) {
	defer wg.Done()
	if latency, ok := probe.Unix(socket); ok {
		status.Online = true
		status.Latency = latency
	}
}
