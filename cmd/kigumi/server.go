package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// serverEnv names the kigumi the commands call when --server does not.
const serverEnv = "KIGUMI_SERVER"

// The one way every command names the kigumi it calls: --server, else
// KIGUMI_SERVER, else the one kigumi auth login signed in to last. A test
// fails a command that declares --server any other way.
const serverHelp = "the kigumi at `URL` (default " + serverEnv + ", else the one kigumi auth login signed in to last)"

// connectNote says, in every usage of a command that calls a kigumi, which
// one it calls and with what token, as connect decides.
const connectNote = `It calls the kigumi at --server, else ` + serverEnv + `, else the one
kigumi auth login signed in to last, with the API token in
KIGUMI_API_TOKEN, else in the file KIGUMI_API_TOKEN_FILE names, such as a
mounted secret, else the one kigumi auth login stored for that kigumi.
`

// serverFlag declares --server on fs.
func serverFlag(fs *flag.FlagSet) *string { return fs.String("server", "", serverHelp) }

// liveServerFlag declares --server on fs for a command that works offline
// and calls a kigumi only when --server names it, as catalog validate:
// KIGUMI_SERVER and a login never turn the call on, so a CI job's checks
// do not change with its environment.
func liveServerFlag(fs *flag.FlagSet, what string) *string {
	return fs.String("server", "", what+" (offline without it), with the API token in KIGUMI_API_TOKEN, else the one kigumi auth login stored for it")
}

// errNoServer is targetServer's answer when nothing names a kigumi.
var errNoServer = errors.New("no --server or " + serverEnv + ", and not signed in to any kigumi; sign in with: kigumi auth login --server <url>")

// targetServer is the kigumi a command calls, normalized: flag, else
// KIGUMI_SERVER, else the last login's; errNoServer when there is none.
func targetServer(flag string) (string, error) {
	if flag == "" {
		flag = os.Getenv(serverEnv)
	}
	if flag == "" {
		c, err := loadCredentials()
		if err != nil {
			return "", err
		}
		if flag = c.Default; flag == "" {
			return "", errNoServer
		}
	}
	return normalizeServer(flag)
}

// connect is the kigumi a command calls and the token it calls with:
// KIGUMI_API_TOKEN, else the file KIGUMI_API_TOKEN_FILE names, else the
// one kigumi auth login stored for that kigumi.
func connect(flag string, stderr io.Writer) (server, token string, err error) {
	if server, err = targetServer(flag); err != nil {
		return "", "", err
	}
	if token, err = envToken(); err != nil {
		return "", "", err
	}
	if token == "" {
		if token, err = storedToken(server, stderr); err != nil {
			return "", "", err
		}
	}
	return server, token, nil
}

// localServer is the kigumi plugins list and health call, which read only
// what core answers anyone: as targetServer, but the one the config file
// at configPath runs ahead of a login, and defaultAddr, a kigumi on this
// machine, rather than none.
func localServer(flag, configPath string) (string, error) {
	if flag == "" {
		flag = os.Getenv(serverEnv)
	}
	if flag == "" && configPath != "" {
		return resolveAddr(configPath)
	}
	s, err := targetServer(flag)
	if errors.Is(err, errNoServer) {
		return defaultAddr, nil
	}
	return s, err
}

// signInHint is how to sign in to server, for errors.
func signInHint(server string) string {
	return fmt.Sprintf("kigumi auth login --server %s", server)
}
