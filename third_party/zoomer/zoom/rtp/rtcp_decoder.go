package rtp

import "github.com/pion/rtcp"

// RtcpProcess parses an RTCP compound packet. A malformed one is an error
// for the caller to log; it used to end the whole process (log.Fatal).
func RtcpProcess(rawPkt []byte) ([]rtcp.Packet, error) {
	return rtcp.Unmarshal(rawPkt)
}
