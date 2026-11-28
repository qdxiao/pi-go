// Command check explicitly tests all modules; root go test ./... excludes nested
// adapter/test modules. Run from the repository root: go run ./tests/check.
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

func main() {
	race := flag.Bool("race", true, "enable race detector")
	vet := flag.Bool("vet", true, "run go vet in every module")
	install := flag.Bool("install", true, "install packages into temporary isolated GOBIN")
	flag.Parse()
	root, e := os.Getwd()
	must(e)
	goBin := os.Getenv("PI_GO_GO")
	if goBin == "" {
		goBin = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	var modules []string
	must(filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "releases") {
			return fs.SkipDir
		}
		if !d.IsDir() && d.Name() == "go.mod" {
			modules = append(modules, filepath.Dir(path))
		}
		return nil
	}))
	sort.Strings(modules)
	bin, e := os.MkdirTemp("", "pi-go-install-*")
	must(e)
	defer os.RemoveAll(bin)
	run := func(dir string, args ...string) {
		rel, _ := filepath.Rel(root, dir)
		fmt.Printf("[%s] go %s\n", rel, strings.Join(args, " "))
		cmd := exec.Command(goBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOBIN="+bin)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		must(cmd.Run())
	}
	for _, module := range modules {
		args := []string{"test", "./...", "-count=1", "-timeout=2m"}
		if *race {
			args = append(args, "-race")
		}
		run(module, args...)
		if *vet {
			run(module, "vet", "./...")
		}
		if *install {
			run(module, "install", "./...")
		}
	}
	fmt.Printf("Verified %d independent modules. External live tests remain opt-in.\n", len(modules))
}
func must(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
