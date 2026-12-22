/*
Copyright © 2023 Tessellated Geometry LLC <https://tessellated.io>
*/
package cmd

import (
	"errors"
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// versionCmd represents the version command
var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Display the current version",
	Run: func(cmd *cobra.Command, args []string) {
		// Go records the module version, the commit and the go version in every binary it builds, so nothing has to be passed in at
		// build time.
		buildInfo, ok := debug.ReadBuildInfo()
		if !ok {
			panic(errors.New("unable to read build info from the planetarium binary"))
		}

		productVersion := buildInfo.Main.Version
		gitRevision := gitRevisionFromBuildInfo(buildInfo)
		goVersion := buildInfo.GoVersion

		fmt.Printf("%s %s\n", binaryIcon, productName)
		fmt.Printf("   - Version: %s\n", productVersion)
		fmt.Printf("   - Git Revision: %s\n", gitRevision)
		fmt.Printf("   - Go Version: %s\n", goVersion)
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
}

// Returns the commit the binary was built from, with -dirty appended when the checkout had uncommitted changes.
//
// Go only records the commit when it builds from a git checkout. A binary built any other way has no commit, and this
// returns "unknown" for it.
func gitRevisionFromBuildInfo(buildInfo *debug.BuildInfo) string {
	revision := ""
	isModified := false
	for _, setting := range buildInfo.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			isModified = setting.Value == "true"
		}
	}

	if revision == "" {
		return "unknown"
	}
	if isModified {
		return revision + "-dirty"
	}
	return revision
}
