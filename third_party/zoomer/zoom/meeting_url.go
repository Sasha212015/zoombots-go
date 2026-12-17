package zoom

import (
	"fmt"
	"net/url"
	"strings"
)

type ZoomMeetingInfo struct {
	MeetingNumber   string
	MeetingPassword string
}

func ParseZoomMeetingUrl(meetingUrl string) (*ZoomMeetingInfo, error) {
	u, err := url.Parse(meetingUrl)
	if err != nil {
		return nil, err
	}

	m, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, err
	}

	splitted := strings.Split(u.Path, "/")
	if len(splitted) != 3 {
		return nil, fmt.Errorf("expected path in meeting url to be /j/18456188")
	}

	// A link without pwd (a meeting without a passcode, or one typed in
	// separately) has an empty password.
	return &ZoomMeetingInfo{
		MeetingNumber:   splitted[2],
		MeetingPassword: m.Get("pwd"),
	}, nil
}
