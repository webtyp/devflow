package main

import (
	"os"

	"webtyp.com/devflow"
	"webtyp.com/devflow/gopushcmd"
)

func main() {
	devflow.MaybeRunStyleTool()
	os.Exit(gopushcmd.Run(os.Args[1:]))
}
