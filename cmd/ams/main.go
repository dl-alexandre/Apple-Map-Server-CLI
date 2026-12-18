package main

import (
	"os"

	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/app"
	fleetcmd "github.com/dl-alexandre/Apple-Map-Server-CLI/internal/fleetcmd"
	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/version"
)

func main() {
	(fleetcmd.Config{
		Name: "ams", Version: version.Version, Repository: "dl-alexandre/Apple-Map-Server-CLI",
		Model:       func() any { return &app.CLI{} },
		Credentials: [][]string{{"AMS_MAPS_TOKEN"}, {"AMS_TEAM_ID", "AMS_KEY_ID", "AMS_PRIVATE_KEY_PATH"}, {"AMS_TEAM_ID", "AMS_KEY_ID", "AMS_PRIVATE_KEY"}},
	}).Start()

	os.Exit(app.Run(os.Args[1:], os.Stdout, os.Stderr))
}
