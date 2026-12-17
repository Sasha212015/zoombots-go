package ext

import (
	"encoding/binary"
	"fmt"
)

// RtpExtVideoFrame is camera video's frame-info extension (id 3, 6 bytes):
// [2 bytes, frame-marking style flags][current frame:2][reference frame:2].
// Zoom's own decoder names these frame ids in its keyframe requests: the
// first names the missing reference, later ones the newest frame.
type RtpExtVideoFrame struct {
	Flags          uint16
	CurrentFrame   uint16
	ReferenceFrame uint16
}

// DecodeRtpExtVideoFrame parses the extension's data.
func DecodeRtpExtVideoFrame(data []byte) (*RtpExtVideoFrame, error) {
	if len(data) < 6 {
		return nil, fmt.Errorf("video frame extension: %d bytes, want 6", len(data))
	}
	return &RtpExtVideoFrame{
		Flags:          binary.BigEndian.Uint16(data[0:2]),
		CurrentFrame:   binary.BigEndian.Uint16(data[2:4]),
		ReferenceFrame: binary.BigEndian.Uint16(data[4:6]),
	}, nil
}
