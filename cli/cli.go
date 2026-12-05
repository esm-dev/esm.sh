package cli

import (
	"fmt"
	"os"
)

const helpMessage = "\033[30mesm.sh - A no-build tool for modern web development.\033[0m" + `

Usage: esm.sh [command] [options]

Commands:
  init [app-name]       Create a no-build website (default: myapp)
  add [...imports]      Add imports to the "importmap" script in index.html
  config [subcommand]   List, set, or unset CLI settings
  login                 Sign in with GitHub
  serve [directory]     Run a no-build website on localhost
  deploy [directory]    Deploy a no-build website
  purge <package|url>   Purge the cache for a package
  tidy                  Clean up and optimize the "importmap" script in index.html

Options:
  --version, -v         Show the version
  --help, -h            Display this help message
`

func Run() {
	if len(os.Args) < 2 {
		fmt.Print(helpMessage)
		return
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = initCommand(os.Args[2:], os.Stdout)
	case "add":
		Add()
	case "tidy":
		Tidy()
	case "config":
		err = configCommand(os.Args[2:], os.Stdout)
	case "login":
		err = loginCommand()
	case "serve":
		err = serveCommand(os.Args[2:])
	case "deploy":
		err = deployCommand()
	case "purge":
		err = purgeCommand()
	case "version":
		fmt.Println("esm.sh CLI " + VERSION)
	default:
		for _, arg := range os.Args[1:] {
			if arg == "--version" {
				fmt.Println("esm.sh CLI " + VERSION)
				return
			}
			if arg == "-v" {
				fmt.Println(VERSION)
				return
			}
		}
		fmt.Print(helpMessage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
