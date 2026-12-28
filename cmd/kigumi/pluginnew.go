package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"kigumi.sadman.xyz/kigumi/internal/naming"
)

// starter is the plugin kigumi plugins new writes, called my-plugin there.
// Its files end in .txt so that they are not part of this module.
//
//go:embed starter
var starter embed.FS

const (
	starterGo = "1.27" // the Go version its go.mod asks for, as core's own
	sdkModule = "kigumi.sadman.xyz/kigumi-plugins/sdk/go"
)

const newUsage = `usage: kigumi plugins new [flags] NAME

Writes a small working plugin in Go into a new folder NAME: a page, its
manifest and a test. Needs Go to build it.

flags:
`

// released is a version that has tags, so the SDK of the same version exists.
var released = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?$`)

func newPluginCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("plugins new", flag.ContinueOnError)
	dir := fl.String("dir", "", "the folder to make (default NAME)")
	module := fl.String("module", "", "the Go module's path (default example.com/NAME)")
	if code, ok := parse(fl, args, newUsage, stdout, stderr); !ok {
		return code
	}
	if fl.NArg() != 1 {
		fmt.Fprint(stderr, "error: name the plugin, such as kigumi plugins new my-services\n")
		return 2
	}
	name := fl.Arg(0)
	if !naming.PluginName.MatchString(name) || name == naming.ReservedPluginName {
		fmt.Fprintf(stderr, "error: %q can't be a plugin's name: use lowercase letters, digits and -, starting with a letter\n", name)
		return 2
	}
	if *dir == "" {
		*dir = name
	}
	if *module == "" {
		*module = "example.com/" + name
	}
	if err := writeStarter(*dir, name, *module); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	// Go finds the SDK. Without a network the plugin is still there.
	tidy := exec.CommandContext(ctx, "go", "mod", "tidy")
	tidy.Dir = *dir
	out, err := tidy.CombinedOutput()

	run := filepath.ToSlash(filepath.Join(*dir, "bin", name))
	if !filepath.IsAbs(*dir) {
		run = "./" + run
	}
	fmt.Fprintf(stdout, "Created %s.\n\n", *dir)
	step := 1
	if err != nil {
		what := strings.TrimSpace(string(out))
		if errors.Is(err, exec.ErrNotFound) {
			what = "Go is not installed. Get it from https://go.dev/dl/"
		}
		fmt.Fprintf(stderr, "Couldn't get the Go SDK:\n%s\n\n", what)
		fmt.Fprintf(stdout, "%d. Get the Go SDK:\n\n     cd %s && go mod tidy\n\n", step, *dir)
		step++
	}
	fmt.Fprintf(stdout, `%d. Add it to kigumi.yml, under plugins:

     - name: %s
       run: %s

%d. Start kigumi where kigumi.yml is. It builds the plugin, and builds it
   again each time you save:

     kigumi dev
`, step, name, run, step+1)
	if err != nil {
		return 1
	}
	return 0
}

// writeStarter writes the starter as name into dir, which must not hold
// anything yet.
func writeStarter(dir, name, module string) error {
	if files, err := os.ReadDir(dir); err == nil && len(files) > 0 {
		return fmt.Errorf("%s is not empty", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	title := []rune(strings.ReplaceAll(name, "-", " "))
	title[0] = unicode.ToUpper(title[0])
	fill := strings.NewReplacer("my-plugin", name, "My plugin", string(title))
	files, err := starter.ReadDir("starter")
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := starter.ReadFile("starter/" + f.Name())
		if err != nil {
			return err
		}
		to := strings.TrimSuffix(f.Name(), ".txt")
		if to == "gitignore" {
			to = ".gitignore"
		}
		if err := os.WriteFile(filepath.Join(dir, to), []byte(fill.Replace(string(b))), 0o644); err != nil {
			return err
		}
	}
	mod := "module " + module + "\n\ngo " + starterGo + "\n"
	if released.MatchString(version) { // the SDK that goes with this kigumi
		mod += "\nrequire " + sdkModule + " " + version + "\n"
	}
	return os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644)
}
