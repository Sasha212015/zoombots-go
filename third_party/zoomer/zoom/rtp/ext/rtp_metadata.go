package ext

type RtpMetadata struct {
	StreamId                    []byte
	ScreenShareResolution       *RtpExtResolution
	ScreenShareFrameInfo        *RtpExtFrameInfo
	VideoFrame                  *RtpExtVideoFrame
	AudioHeaderEncryptedPayload []byte
	// AudioHeaderInPayload is set when the encryption header (ciphertext length,
	// IV length, IV) is at the start of the RTP payload instead of in extension 6.
	AudioHeaderInPayload bool
}
