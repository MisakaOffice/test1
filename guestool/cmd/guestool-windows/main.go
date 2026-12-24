package main

import (
	"flag"
	"log"

	"clouddesktop/guestool/internal/agent"
)

func main() {
	name := flag.String("service", "", "run under the Windows service control manager with this service name")
	path := flag.String("config", agent.ConfigPath(), "Guestool configuration file")
	flag.Parse()
	if *name != "" {
		if err := dispatchService(*name, *path); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := agent.RunFromConfig(*path); err != nil {
		log.Fatal(err)
	}
}
