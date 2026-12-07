module github.com/suhteevah/prusa-driver-cc2

go 1.26.11

require (
	github.com/eclipse/paho.mqtt.golang v1.5.2
	github.com/mochi-mqtt/server/v2 v2.7.9
	github.com/prusa3d/prusa-connect/sdk v0.0.0
)

require (
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/rs/xid v1.4.0 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sync v0.19.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

// The sdk module carries no published version, so a driver is built against the
// sdk directory of a prusa-connect checkout. Swap this for a require once
// the module is tagged.
replace github.com/prusa3d/prusa-connect/sdk => ../prusa-connect/sdk
