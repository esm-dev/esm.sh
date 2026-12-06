package cli

const versionHelpMessage = `Show the esm.sh CLI version

Usage: esm.sh version [options]

Options:
  --help, -h  Show help message
`

// could be overridden by `-ldflags`
var VERSION = "v0.2.0"
