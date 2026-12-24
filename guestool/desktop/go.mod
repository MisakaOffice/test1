module clouddesktop/guestool/desktop

go 1.27.3

require (
	clouddesktop/desktop-ui v0.0.0
	clouddesktop/guestool v0.0.0
	clouddesktop/shared v0.0.0
	github.com/egoist/mygo v0.9.2
)

require (
	github.com/Microsoft/go-winio v0.6.2 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/net v0.59.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)

replace clouddesktop/desktop-ui => ../../desktop-ui

replace clouddesktop/guestool => ..

replace clouddesktop/shared => ../../shared
