package cli

import (
	"fmt"
	"os"
)

const cliHelpMessage = "\033[30mesm.sh - A no-build tool for modern web development.\033[0m" + `

Usage: esm.sh [command] [options]

Commands:
  init [app-name]       Choose a website framework, style, and language
  add [...imports]      Add imports to the "importmap" script in index.html
  config [subcommand]   Manage CLI settings
  login                 Sign in with GitHub
  whoami                Show the signed-in GitHub username
  serve [directory]     Run a no-build website on localhost
  deploy [directory]    Deploy a no-build website
  purge <specifier>     Purge the cache for a package
  tidy                  Clean up and optimize the "importmap" script in index.html
  version               Show the esm.sh CLI version

Options:
  --version, -v         Show the version
  --help, -h            Display this help message
`

func Run() {
	if len(os.Args) < 2 {
		fmt.Print(cliHelpMessage)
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
	case "whoami":
		err = whoamiCommand()
	case "serve":
		err = serveCommand(os.Args[2:])
	case "deploy":
		err = deployCommand()
	case "purge":
		err = purgeCommand()
	case "version":
		if len(os.Args) > 2 && (os.Args[2] == "--help" || os.Args[2] == "-h") {
			fmt.Print(versionHelpMessage)
			return
		}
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
		if os.Args[1] != "--help" && os.Args[1] != "-h" && os.Args[1] != "help" {
			err = fmt.Errorf("unknown command %q\n\n%s", os.Args[1], cliHelpMessage)
			break
		}
		fmt.Print(cliHelpMessage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
