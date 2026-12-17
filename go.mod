module zoombots

go 1.22

require (
	github.com/RealKeyboardWarrior/zoomer v0.0.0-20261122184504-f9cfd02095ae
	github.com/google/uuid v1.6.0
)

require (
	github.com/gorilla/websocket v1.4.2 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.10 // indirect
	github.com/pion/rtp v1.7.13 // indirect
	github.com/pion/webrtc/v3 v3.1.49 // indirect
)

// Keep the local Meeting SDK JWT fix until it is available upstream.
replace github.com/RealKeyboardWarrior/zoomer => ./third_party/zoomer

// Подставь актуальный commit при go get:
//   go get github.com/RealKeyboardWarrior/zoomer@main
