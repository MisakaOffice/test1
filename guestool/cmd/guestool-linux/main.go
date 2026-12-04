package main

import (
	"log"

	"clouddesktop/guestool/internal/agent"
)

func main() {
	if err := agent.RunFromConfig(agent.ConfigPath()); err != nil {
		log.Fatal(err)
	}
}
