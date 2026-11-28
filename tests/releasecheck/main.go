// Command releasecheck builds a local Go module proxy and verifies real go get
// from a clean consumer, without publishing to GitHub.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type module struct {
	Path, Version, ZipSHA256 string
	Bytes                    int
}

func main() {
	out := flag.String("out", "releases/v"+pi.Version, "local output directory")
	flag.Parse()
	root, e := os.Getwd()
	must(e)
	destination, e := filepath.Abs(*out)
	must(e)
	proxy := filepath.Join(destination, "proxy")
	must(os.MkdirAll(proxy, 0755))
	if e := os.Remove(filepath.Join(destination, "manifest.json")); e != nil && !os.IsNotExist(e) {
		must(e)
	}
	version := "v" + pi.Version
	goBin := os.Getenv("PI_GO_GO")
	if goBin == "" {
		goBin = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	dirs := []string{"."}
	children, e := os.ReadDir(filepath.Join(root, "adapters"))
	must(e)
	for _, child := range children {
		if child.IsDir() {
			if _, e = os.Stat(filepath.Join(root, "adapters", child.Name(), "go.mod")); e == nil {
				dirs = append(dirs, filepath.Join("adapters", child.Name()))
			}
		}
	}
	var manifest []module
	var install []string
	for _, dir := range dirs {
		base := filepath.Join(root, dir)
		mod, e := os.ReadFile(filepath.Join(base, "go.mod"))
		must(e)
		modulePath := strings.Fields(string(mod))[1]
		// Rewrite only the packaged first-party requirements and remove the local
		// development replace. Third-party versions remain exactly pinned.
		lines := strings.Split(string(mod), "\n")
		var rewritten []string
		for _, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "replace ") {
				continue
			}
			line = regexp.MustCompile(`(github.com/qdxiao/pi-go(?:/adapters/[a-z]+)?) v0\.0\.0`).ReplaceAllString(line, "${1} "+version)
			rewritten = append(rewritten, line)
		}
		mod = []byte(strings.Join(rewritten, "\n"))
		var data bytes.Buffer
		writer := zip.NewWriter(&data)
		must(filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != base {
					if d.Name() == ".git" || d.Name() == "releases" {
						return fs.SkipDir
					}
					if _, e := os.Stat(filepath.Join(path, "go.mod")); e == nil {
						return fs.SkipDir
					}
				}
				return nil
			}
			if d.Name() == ".DS_Store" {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, e := filepath.Rel(base, path)
			if e != nil {
				return e
			}
			body, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if rel == "go.mod" {
				body = mod
			}
			header := &zip.FileHeader{Name: modulePath + "@" + version + "/" + filepath.ToSlash(rel), Method: zip.Deflate}
			header.SetModTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
			entry, e := writer.CreateHeader(header)
			if e != nil {
				return e
			}
			_, e = entry.Write(body)
			return e
		}))
		must(writer.Close())
		location := filepath.Join(proxy, filepath.FromSlash(modulePath), "@v")
		must(os.MkdirAll(location, 0755))
		must(os.WriteFile(filepath.Join(location, version+".zip"), data.Bytes(), 0644))
		must(os.WriteFile(filepath.Join(location, version+".mod"), mod, 0644))
		info, _ := json.Marshal(map[string]string{"Version": version, "Time": "2026-11-01T00:00:00Z"})
		must(os.WriteFile(filepath.Join(location, version+".info"), info, 0644))
		must(os.WriteFile(filepath.Join(location, "list"), []byte(version+"\n"), 0644))
		sum := sha256.Sum256(data.Bytes())
		manifest = append(manifest, module{Path: modulePath, Version: version, ZipSHA256: hex.EncodeToString(sum[:]), Bytes: data.Len()})
		install = append(install, modulePath+"@"+version)
	}
	consumer, e := os.MkdirTemp("", "pi-go-clean-consumer-*")
	must(e)
	defer os.RemoveAll(consumer)
	must(os.WriteFile(filepath.Join(consumer, "go.mod"), []byte("module example.invalid/pi-go-consumer\n\ngo 1.23\n"), 0644))
	must(os.WriteFile(filepath.Join(consumer, "main.go"), []byte(consumerSource), 0644))
	// Respect the host's configured public/private mirror rather than forcing a
	// particular public endpoint (which may be unreachable in the host network).
	configured, e := exec.Command(goBin, "env", "GOPROXY").Output()
	must(e)
	fallback := strings.TrimSpace(string(configured))
	proxyValue := "file://" + filepath.ToSlash(proxy)
	if fallback != "" && fallback != "off" {
		proxyValue += "," + fallback
	}
	environment := append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY="+proxyValue, "GONOSUMDB=github.com/qdxiao/pi-go*", "GOMODCACHE="+filepath.Join(consumer, "cache"))
	run := func(args ...string) {
		fmt.Println("consumer: go", strings.Join(args, " "))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, goBin, args...)
		cmd.Dir = consumer
		cmd.Env = environment
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		must(cmd.Run())
	}
	run(append([]string{"get"}, install...)...)
	run("run", ".")
	report := struct {
		Version           string
		Modules           []module
		Consumer          string
		PubliclyPublished bool
	}{version, manifest, "PASS: clean go get via local proxy, public APIs, SQLite reopen/Resume and all optional modules", false}
	encoded, e := json.MarshalIndent(report, "", "  ")
	must(e)
	must(os.WriteFile(filepath.Join(destination, "manifest.json"), append(encoded, '\n'), 0644))
	fmt.Println("Local release verified:", destination)
}
func must(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

const consumerSource = `package main
import("context";"errors";"fmt";"os";"path/filepath";
pi "github.com/qdxiao/pi-go";"github.com/qdxiao/pi-go/memory";
"github.com/qdxiao/pi-go/adapters/gormstore";
chat "github.com/qdxiao/pi-go/adapters/chatcompletions";
schema "github.com/qdxiao/pi-go/adapters/jsonschema";
"github.com/qdxiao/pi-go/adapters/mcphttp";
"github.com/qdxiao/pi-go/adapters/cloudstore";
oteladapter "github.com/qdxiao/pi-go/adapters/otel";
"go.opentelemetry.io/otel/metric/noop";
tracenoop "go.opentelemetry.io/otel/trace/noop")
type model struct{fail bool}
func(m model)Generate(context.Context,pi.ModelRequest,func(string))(pi.Message,error){if m.fail{return pi.Message{},errors.New("interrupted")};return pi.Message{Role:pi.RoleAssistant,Content:"restored"},nil}
func main(){ctx:=context.Background();dir,e:=os.MkdirTemp("","consumer-sqlite-*");must(e);defer os.RemoveAll(dir);dsn:=filepath.Join(dir,"state.db");store,e:=gormstore.Open("sqlite",dsn);must(e);must(store.Migrate(ctx));sessions,e:=pi.NewSessions(store);must(e);scope:=pi.Scope{TenantID:"consumer"};_,e=sessions.Create(ctx,scope,"s");must(e);runtime,e:=pi.New(pi.Config{Store:store,Model:model{fail:true},Validator:schema.New(nil)});must(e);_,e=runtime.Run(ctx,pi.Request{ID:"r",SessionID:"s",Scope:scope,Messages:[]pi.Message{{Role:pi.RoleUser,Content:"start"}}});if e==nil{panic("expected interruption")};db,e:=store.DB().DB();must(e);must(db.Close());store,e=gormstore.Open("sqlite",dsn);must(e);db,e=store.DB().DB();must(e);defer db.Close();runtime,e=pi.New(pi.Config{Store:store,Model:model{}});must(e);s,e:=runtime.Resume(ctx,scope,"r");must(e);if s.Status!=pi.RunCompleted{panic("not recovered")};page,e:=(pi.Journal{Store:store}).Replay(ctx,scope,"r",0,1000);must(e);if len(page.Events)==0{panic("missing journal")};_,e=chat.NewDeepSeek(chat.Options{APIKey:"test-only-no-request",Model:"configured-model"});must(e);_,e=mcphttp.New(mcphttp.Options{Endpoint:"https://tools.example.invalid/mcp",Prefix:"test_",ServerVersion:"1"});must(e);var _ cloudstore.Backend=cloudstore.S3Backend{};var _ cloudstore.Backend=cloudstore.OSSBackend{};_,e=oteladapter.New(noop.NewMeterProvider().Meter("consumer"),tracenoop.NewTracerProvider().Tracer("consumer"));must(e);_ = memory.NewResources();fmt.Println("clean consumer passed",pi.Version)}
func must(e error){if e!=nil{panic(e)}}
`
