package zoom

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func httpGet(client *http.Client, url string, headers http.Header) (*http.Response, error) {
	request, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	request.Header = headers
	return client.Do(request)
}

func (session *ZoomSession) generateSignatureJWT() string {
	meetingNumber := session.MeetingNumber
	timestamp := strconv.FormatInt((time.Now().UTC().UnixNano()/1e6)-30000, 10)

	h := hmac.New(sha256.New, []byte(session.ZoomApiSecret))
	h.Write([]byte(base64.StdEncoding.EncodeToString([]byte(session.ZoomApiKey + meetingNumber + timestamp + ZOOM_ROLE))))
	return base64.StdEncoding.EncodeToString([]byte(session.ZoomApiKey + "." + meetingNumber + "." + timestamp + "." + ZOOM_ROLE + "." + base64.StdEncoding.EncodeToString(h.Sum(nil))))
}

func (session *ZoomSession) generateSignatureSDK() string {
	meetingNumber := session.MeetingNumber
	// Keep the issue time close to now; Zoom's Meeting SDK JWT examples use a
	// 30 second clock-skew allowance. Both exp and tokenExp must be at least
	// 30 minutes after iat.
	iat := time.Now().Unix() - 30
	exp := iat + 2*60*60

	header := []byte(`{"alg":"HS256","typ":"JWT"}`)
	key := strconv.Quote(session.ZoomApiKey)
	payload := []byte(fmt.Sprintf(`{"appKey":%s,"sdkKey":%s,"iat":%d,"exp":%d,"tokenExp":%d,"mn":%s,"role":0}`, key, key, iat, exp, exp, strconv.Quote(meetingNumber)))
	message := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)

	h := hmac.New(sha256.New, []byte(session.ZoomApiSecret))
	h.Write([]byte(message))
	return message + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func (session *ZoomSession) GetMeetingInfoData() (*MeetingInfo, string, error) {
	var meetingInfo MeetingInfo

	// generate info url
	values := url.Values{}
	values.Set("meetingNumber", session.MeetingNumber)
	values.Set("userName", session.Username)
	values.Set("passWord", session.MeetingPassword)
	switch apiType := session.ZoomApiType; apiType {
	case ZOOM_JWT_API_TYPE:
		values.Set("signatureType", "api")
		values.Set("signature", session.generateSignatureJWT())
	case ZOOM_SDK_API_TYPE:
		values.Set("signatureType", "sdk")
		values.Set("signature", session.generateSignatureSDK())
	}
	values.Set("apiKey", session.ZoomApiKey)
	values.Set("lang", "en-US")
	values.Set("userEmail", "")
	values.Set("cv", "6.10.0")
	values.Set("proxy", "1")
	values.Set("sdkOrigin", "aHR0cDovL2xvY2FsaG9zdDo5OTk5")
	values.Set("tk", "")
	values.Set("ztk", "")
	values.Set("sdkUrl", "aHR0cDovL2xvY2FsaG9zdDo5OTk5L21lZXRpbmcuaHRtbA")
	values.Set("captcha", "")
	values.Set("captchaName", "")
	values.Set("suid", "")
	values.Set("callback", "axiosJsonpCallback1")
	infoUrl := (&url.URL{
		Scheme:   "https",
		Host:     "zoom.us",
		Path:     "/api/v1/wc/info",
		RawQuery: values.Encode(),
	}).String()

	response, err := httpGet(session.httpClient, infoUrl, httpHeaders())
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()

	data, err := ioutil.ReadAll(response.Body)
	if err != nil {
		return nil, "", err
	}

	getStringInBetweenTwoString := func(str []byte, startS []byte, endS []byte) []byte {
		s := bytes.Index(str, startS)
		if s == -1 {
			return nil
		}
		newS := str[s+len(startS):]

		// LastIndex: the JSONP body can contain ")" inside string values.
		e := bytes.LastIndex(newS, endS)
		if e == -1 {
			return nil
		}
		return newS[:e]
	}

	jsonData := getStringInBetweenTwoString(data, []byte("axiosJsonpCallback1("), []byte(")"))
	err = json.Unmarshal(jsonData, &meetingInfo)
	if err != nil {
		return nil, "", err
	}

	if meetingInfo.ErrorCode > 0 {
		return nil, "", fmt.Errorf("Zoom wc/info error %d (tid=%s): %s", meetingInfo.ErrorCode, meetingInfo.Result.Tid, meetingInfo.ErrorMessage)
	}

	var cookieString string
	for _, cookieValue := range response.Cookies() {
		// skip "cred" and empty cookies
		if cookieValue.Name == "cred" || cookieValue.Value != "" {
			cookieString += fmt.Sprintf("%s=%s; ", cookieValue.Name, cookieValue.Value)
		}
	}
	// remove trailing ";"" if it exists
	cookieString = strings.TrimSuffix(cookieString, "; ")

	return &meetingInfo, cookieString, nil
}

func getRwgPingServer(meetingInfo *MeetingInfo) *RwgInfo {
	var rwgPingInfo RwgInfo

	for key, value := range meetingInfo.Result.EncryptedRWC {
		rwgPingInfo.Rwg = key
		rwgPingInfo.RwcAuth = value
		break
	}

	return &rwgPingInfo
}

// @TODO(bug): if meeting not joinable, returns all false.
func (session *ZoomSession) getRwgPingData(meetingInfo *MeetingInfo, pingRwcServer *RwgInfo) (*RwgInfo, error) {

	headers := httpHeaders()
	headers["Content-Type"] = []string{"application/x-www-form-urlencoded"}

	pingUrl := (&url.URL{
		Scheme: "https",
		Host:   pingRwcServer.Rwg,
		Path:   fmt.Sprintf("/wc/ping/%s", meetingInfo.Result.MeetingNumber),
		// @TODO(security): THE ORDER OF PARAMTERS IS VERY IMPORTANT! IT DOES NOT WORK OTHERWISE
		RawQuery: fmt.Sprintf("ts=%d&auth=%s&rwcToken=%s&dmz=1", meetingInfo.Result.Ts, meetingInfo.Result.Auth, pingRwcServer.RwcAuth),
		// RawQuery: values.Encode(),
	}).String()

	response, err := httpGet(session.httpClient, pingUrl, headers)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	var rwgPingInfo RwgInfo
	err = json.NewDecoder(response.Body).Decode(&rwgPingInfo)
	if err != nil {
		return nil, err
	}

	return &rwgPingInfo, nil
}
