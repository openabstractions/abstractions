// Run a corruption-demo probe against the exact fixture server this command owns.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
)

type config struct {
	engine, executable, model, log, prompt, store string
	port, seconds                                 int
	allowRefusal, listModels                      bool
}

func main() {
	flagSet := flag.NewFlagSet("model-fixture-server", flag.ExitOnError)
	var cfg config
	flagSet.StringVar(&cfg.engine, "engine", "", "llama or ollama")
	flagSet.StringVar(&cfg.executable, "executable", "", "path or program name of the fixture executable")
	flagSet.StringVar(&cfg.model, "model", "", "GGUF file (llama) or model name (ollama)")
	flagSet.StringVar(&cfg.log, "log", "", "owned server output file")
	flagSet.StringVar(&cfg.prompt, "prompt", "", "test prompt")
	flagSet.StringVar(&cfg.store, "store", "", "private Ollama model directory")
	flagSet.IntVar(&cfg.port, "port", 0, "private IPv4 loopback port")
	flagSet.IntVar(&cfg.seconds, "timeout", 0, "probe deadline and separate process cleanup deadline, each in seconds")
	flagSet.BoolVar(&cfg.allowRefusal, "allow-refusal", false, "report an engine's refusal of the corrupted input")
	flagSet.BoolVar(&cfg.listModels, "list-models", false, "print the Ollama model listing")
	flagSet.Parse(os.Args[1:])
	if flagSet.NArg() != 0 || !cfg.valid() {
		flagSet.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, cfg, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%s fixture: %v\nlog: %s\n", cfg.engine, err, cfg.log)
		cancel()
		os.Exit(1)
	}
}

func (c config) valid() bool {
	return c.seconds > 0 && c.seconds <= int((24*time.Hour)/time.Second) && c.port > 0 && c.port <= 65535 &&
		c.executable != "" && c.log != "" && c.model != "" &&
		(c.engine == "llama" || (c.engine == "ollama" && c.store != ""))
}

func (c config) startOptions(address, home string, output *os.File) (supervision.Options, error) {
	image, err := exec.LookPath(c.executable)
	if err != nil {
		return supervision.Options{}, err
	}
	image, err = filepath.Abs(image)
	if err != nil {
		return supervision.Options{}, err
	}
	options := supervision.Options{Executable: image, Stdout: output, Stderr: output, ForceTimeout: time.Duration(c.seconds) * time.Second}
	if c.engine == "llama" {
		model, err := filepath.Abs(c.model)
		if err != nil {
			return supervision.Options{}, err
		}
		options.Args = []string{"-m", model, "--host", "127.0.0.1", "--port", strconv.Itoa(c.port), "-c", "512", "-ngl", "0"}
	} else {
		store, err := filepath.Abs(c.store)
		if err != nil {
			return supervision.Options{}, err
		}
		options.Args = []string{"serve"}
		options.Env = ollamaEnvironment(os.Environ(), address, store, home)
	}
	return options, nil
}

func ollamaEnvironment(inherited []string, address, store, home string) []string {
	settings := map[string]string{
		"OLLAMA_HOST": address, "OLLAMA_MODELS": store, "OLLAMA_NO_CLOUD": "1",
		"HOME": home, "USERPROFILE": home, "APPDATA": home, "LOCALAPPDATA": home,
		"XDG_CONFIG_HOME": home, "XDG_CACHE_HOME": home, "XDG_DATA_HOME": home,
		"TEMP": home, "TMP": home, "NO_PROXY": "127.0.0.1",
	}
	var env []string
	for _, entry := range inherited {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if _, overridden := settings[name]; overridden || strings.HasPrefix(name, "OLLAMA_") || strings.HasSuffix(name, "_PROXY") {
			continue
		}
		env = append(env, entry)
	}
	for name, value := range settings {
		env = append(env, name+"="+value)
	}
	return env
}

type serverLog struct {
	ready   chan struct{}
	done    chan struct{}
	refused bool
	err     error
}

func watchServerLog(stream io.Reader, log io.Writer, engine, address string) *serverLog {
	s := &serverLog{ready: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		scan := bufio.NewScanner(stream)
		scan.Buffer(make([]byte, 4096), 1<<20)
		ready := false
		for scan.Scan() {
			line := scan.Text()
			if _, s.err = fmt.Fprintln(log, line); s.err != nil {
				return
			}
			if !ready && readinessLine(line, engine, address) {
				ready = true
				close(s.ready)
			}
			if strings.Contains(line, "exiting due to model loading error") {
				s.refused = true
			}
		}
		s.err = scan.Err()
	}()
	return s
}

func readinessLine(line, engine, address string) bool {
	switch engine {
	case "llama":
		return strings.HasSuffix(strings.TrimSpace(line), "listening on http://"+address)
	case "ollama":
		return strings.Contains(line, "Listening on "+address+" (version ")
	default:
		return false
	}
}

func run(parent context.Context, cfg config, output io.Writer) (err error) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.seconds)*time.Second)
	defer cancel()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.port))
	// This preflight leaves a busy endpoint alone. Every later HTTP connection
	// must still prove its actual peer in case ownership changes after Close.
	probe, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", address)
	if err != nil {
		return fmt.Errorf("cannot own port %s; existing server left alone: %w", address, err)
	}
	if err := probe.Close(); err != nil {
		return err
	}
	log, err := os.Create(cfg.log)
	if err != nil {
		return err
	}
	defer log.Close()
	var home string
	if cfg.engine == "ollama" {
		dir, pathErr := filepath.Abs(filepath.Dir(cfg.log))
		if pathErr != nil {
			return pathErr
		}
		home, err = os.MkdirTemp(dir, "ollama-home-")
		if err != nil {
			return err
		}
		defer func() {
			// If cleanup could not confirm exit, retain the private home with
			// the logs to avoid removing files a terminating process still uses.
			if !errors.Is(err, errCleanupUnconfirmed) {
				err = errors.Join(err, os.RemoveAll(home))
			}
		}()
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer read.Close()
	options, err := cfg.startOptions(address, home, write)
	if err != nil {
		write.Close()
		return err
	}
	child, err := supervision.Start(ctx, options)
	write.Close()
	if err != nil {
		return err
	}
	logs := watchServerLog(read, log, cfg.engine, address)
	defer func() {
		err = errors.Join(err, stopFixture(child, read, logs, options.ForceTimeout))
	}()

	ready, waitErr := waitForReadiness(ctx, logs)
	if waitErr != nil {
		return waitErr
	}
	if !ready {
		if cfg.engine == "llama" && cfg.allowRefusal && logs.refused {
			type exit struct {
				code int
				err  error
			}
			stopped := make(chan exit, 1)
			go func() {
				code, err := child.Wait()
				stopped <- exit{code, err}
			}()
			select {
			case result := <-stopped:
				if result.err == nil && result.code != 0 {
					fmt.Fprintf(output, "   loaded: NO (llama.cpp refused the model; exit %d)\n", result.code)
					return nil
				}
			case <-ctx.Done():
				return fmt.Errorf("wait for owned server to exit after model refusal: %w", ctx.Err())
			}
		}
		return errors.New("owned server closed its log before announcing readiness")
	}
	base := "http://" + address
	client, err := enginehttp.NewClient(base, identity.Process{PID: child.PID(), StartTime: child.StartTime()})
	if err != nil {
		return err
	}
	return queryEngine(ctx, client, base, cfg, output)
}

var errCleanupUnconfirmed = errors.New("owned fixture process tree cleanup unconfirmed")

func stopFixture(child *supervision.Process, stream *os.File, logs *serverLog, budget time.Duration) error {
	done := make(chan error, 1)
	go func() {
		// Stop and join before waiting on EOF from inherited handles.
		stopErr := child.Stop()
		_, waitErr := child.Wait()
		if stopErr != nil || waitErr != nil {
			stream.Close()
			waitErr = errors.Join(errCleanupUnconfirmed, waitErr)
		}
		<-logs.done
		done <- errors.Join(stopErr, waitErr, logs.err)
	}()
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	select {
	case err := <-done:
		return err
	case <-deadline.C:
		// The launcher exits unsuccessfully; its KILL_ON_JOB_CLOSE handle
		// still belongs to this job and is closed by the kernel on exit.
		return errCleanupUnconfirmed
	}
}

func waitForReadiness(ctx context.Context, logs *serverLog) (bool, error) {
	select {
	case <-logs.ready:
		return true, nil
	case <-logs.done:
		return false, logs.err
	case <-ctx.Done():
		return false, fmt.Errorf("wait for owned server readiness: %w", ctx.Err())
	}
}

func queryEngine(ctx context.Context, client *http.Client, base string, cfg config, output io.Writer) error {
	path, answerKey := "/completion", "content"
	payload := map[string]any{"prompt": cfg.prompt, "n_predict": 24, "temperature": 0, "seed": 1}
	if cfg.engine == "llama" {
		if _, err := requestJSON(ctx, client, base+"/health", nil); err != nil {
			return err
		}
		fmt.Fprintln(output, "   loaded: yes")
	} else {
		tags, err := requestJSON(ctx, client, base+"/api/tags", nil)
		if err != nil {
			return err
		}
		if cfg.listModels {
			fmt.Fprintf(output, "   models: %s\n", tags["models"])
		}
		path, answerKey = "/api/generate", "response"
		payload = map[string]any{"model": cfg.model, "prompt": cfg.prompt, "stream": false,
			"options": map[string]any{"temperature": 0, "seed": 1, "num_predict": 24}}
	}
	response, err := requestJSON(ctx, client, base+path, payload)
	if err != nil {
		return err
	}
	if answer, ok := response[answerKey]; ok {
		fmt.Fprintf(output, "   answer: %s\n", answer)
	}
	if reason, ok := response["done_reason"]; ok {
		fmt.Fprintf(output, "   done_reason: %s\n", reason)
	}
	if failure, ok := response["error"]; ok {
		fmt.Fprintf(output, "   error: %s\n", failure)
		if cfg.allowRefusal {
			return nil
		}
		return errors.New("engine reported a failure")
	}
	if _, ok := response[answerKey]; !ok {
		return errors.New("engine did not answer the probe")
	}
	return nil
}

func requestJSON(ctx context.Context, client *http.Client, target string, payload map[string]any) (map[string]json.RawMessage, error) {
	method := http.MethodGet
	var data []byte
	if payload != nil {
		method = http.MethodPost
		var err error
		if data, err = json.Marshal(payload); err != nil {
			return nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if data != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	result, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer result.Body.Close()
	allowed := result.StatusCode >= 200 && result.StatusCode < 300
	engineError := payload != nil && result.StatusCode >= 400 && result.StatusCode < 600
	if !allowed && !engineError {
		return nil, fmt.Errorf("%s: unexpected HTTP status %d", request.URL.Path, result.StatusCode)
	}
	const maxResponse = 2 << 20
	body, err := io.ReadAll(io.LimitReader(result.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponse {
		return nil, fmt.Errorf("%s: fixture response exceeded %d bytes", request.URL.Path, maxResponse)
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, err
	}
	if value == nil || (engineError && value["error"] == nil) {
		return nil, fmt.Errorf("%s: missing engine response or error", request.URL.Path)
	}
	return value, nil
}
