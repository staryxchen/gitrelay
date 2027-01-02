package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
)

var (
	version   = "dev"
	commit    = ""
	buildTime = "unknown"
)

type cliCommand uint8

const (
	cmdServe cliCommand = iota + 1
	cmdCheckConfig
	cmdHealthcheck
	cmdVersion
	cmdHelp
)

// exitCodeConfig matches sysexits.h EX_CONFIG so systemd RestartPreventExitStatus=78
// can distinguish fatal configuration errors from transient runtime failures.
const exitCodeConfig = 78

const cliUsage = "usage: gitrelay [check-config | healthcheck | --version | version | --help | -h | help]"

const cliHelp = cliUsage + `

Commands:
  (none)        Start the gitrelay HTTP server
  check-config  Validate environment or --env-file configuration without starting the server
  healthcheck   Check the /healthz endpoint on LISTEN_ADDR (default 127.0.0.1:8080; supports --env-file)
  version       Print version and build metadata (--version)
  help          Show this help message (--help, -h)

Environment:
  LISTEN_ADDR              Loopback listen address (default 127.0.0.1:8080; 127.0.0.1, ::1, or localhost; port 1-65535)
  MAX_CONCURRENT           Max concurrent upstream requests (default 8; integer 1-10000)
  REQUESTS_PER_SECOND      Sustained request rate limit (default 10; integer 1-10000)
  REQUEST_BURST            Request rate limit burst capacity (default 20; integer 1-10000)
  GIT_REQUEST_MAX_BYTES    Max Git read request body in bytes (default 33554432; 1 to 1 GiB)
  GIT_PUSH_MAX_BYTES       Max Git push request body in bytes (default 134217728; 1 to 1 GiB)
  ENABLE_AUTH_PASSTHROUGH  Forward client Authorization to github.com (default false; true or false)
  ENABLE_PUSH              Allow git-receive-pack push endpoints (default false; requires ENABLE_AUTH_PASSTHROUGH=true)
  ENABLE_RELEASE_DOWNLOAD  Allow public GitHub Release asset downloads (default false; true or false)
  ENABLE_ARCHIVE_DOWNLOAD  Allow public GitHub Archive downloads (default false; true or false)
  ENABLE_RAW_DOWNLOAD      Allow public GitHub raw file downloads (default false; true or false)
  ENABLE_LFS               Allow read-only Git LFS batch and object downloads (default false; true or false)
  ENABLE_RELEASE_METADATA  Allow public read-only GitHub release and tag metadata API (default false; true or false)
  ENABLE_LANDING_PAGE      Serve plain-text usage guide on GET / (default true; true or false)
  ALLOWED_REPOS            Optional comma-separated repository allowlist (owner/* or owner/repo; default empty)
  BLOCKED_REPOS            Optional comma-separated repository blocklist (owner/* or owner/repo; overrides ALLOWED_REPOS)`

const checkConfigUsage = "usage: gitrelay check-config [--env-file <path>]"

const checkConfigHelp = checkConfigUsage + `

Validate gitrelay configuration without binding LISTEN_ADDR or starting the server.

Options:
  --env-file <path>  Validate a systemd-style environment file instead of process environment variables
  --help, -h         Show this help message`

const healthcheckUsage = "usage: gitrelay healthcheck [--env-file <path>]"

const healthcheckHelp = healthcheckUsage + `

Check the /healthz endpoint on LISTEN_ADDR (default 127.0.0.1:8080).

Options:
  --env-file <path>  Read LISTEN_ADDR from a systemd-style environment file instead of process environment variables
  --help, -h         Show this help message`

type parsedCLI struct {
	cmd     cliCommand
	envFile string
	help    bool
}

type buildInfo struct {
	Version   string
	Commit    string
	BuildTime string
}

func (b buildInfo) String() string {
	return fmt.Sprintf("gitrelay %s (commit %s, built %s)", b.Version, b.Commit, b.BuildTime)
}

func parseCommand(args []string) (parsedCLI, error) {
	if len(args) == 0 {
		return parsedCLI{cmd: cmdServe}, nil
	}
	switch args[0] {
	case "check-config":
		return parseEnvFileSubcommand(cmdCheckConfig, checkConfigUsage, args[1:])
	case "healthcheck":
		return parseEnvFileSubcommand(cmdHealthcheck, healthcheckUsage, args[1:])
	case "--version", "version":
		if len(args) > 1 {
			return parsedCLI{}, fmt.Errorf("unexpected argument: %s\n%s", args[1], cliUsage)
		}
		return parsedCLI{cmd: cmdVersion}, nil
	case "--help", "-h", "help":
		if len(args) > 1 {
			return parsedCLI{}, fmt.Errorf("unexpected argument: %s\n%s", args[1], cliUsage)
		}
		return parsedCLI{cmd: cmdHelp}, nil
	default:
		if strings.HasPrefix(args[0], "-") {
			return parsedCLI{}, fmt.Errorf("unknown flag: %s\n%s", args[0], cliUsage)
		}
		return parsedCLI{}, fmt.Errorf("unknown command: %s\n%s", args[0], cliUsage)
	}
}

func parseEnvFileSubcommand(cmd cliCommand, usage string, rest []string) (parsedCLI, error) {
	parsed := parsedCLI{cmd: cmd}
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch {
		case arg == "--help" || arg == "-h":
			parsed.help = true
		case arg == "--env-file":
			if parsed.envFile != "" {
				return parsedCLI{}, fmt.Errorf("duplicate flag: --env-file\n%s", usage)
			}
			if i+1 >= len(rest) {
				return parsedCLI{}, fmt.Errorf("flag requires a value: --env-file\n%s", usage)
			}
			i++
			if rest[i] == "" {
				return parsedCLI{}, fmt.Errorf("flag requires a non-empty value: --env-file\n%s", usage)
			}
			parsed.envFile = rest[i]
		case strings.HasPrefix(arg, "--env-file="):
			if parsed.envFile != "" {
				return parsedCLI{}, fmt.Errorf("duplicate flag: --env-file\n%s", usage)
			}
			val := strings.TrimPrefix(arg, "--env-file=")
			if val == "" {
				return parsedCLI{}, fmt.Errorf("flag requires a non-empty value: --env-file\n%s", usage)
			}
			parsed.envFile = val
		case strings.HasPrefix(arg, "-"):
			return parsedCLI{}, fmt.Errorf("unknown flag: %s\n%s", arg, usage)
		default:
			return parsedCLI{}, fmt.Errorf("unexpected argument: %s\n%s", arg, usage)
		}
	}
	return parsed, nil
}

func resolveBuildInfo(ver, rev, built string, bi *debug.BuildInfo) buildInfo {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		ver = "dev"
	}
	rev = strings.TrimSpace(rev)
	if rev == "" {
		rev = vcsCommit(bi)
	}
	built = strings.TrimSpace(built)
	if built == "" {
		built = "unknown"
	}
	return buildInfo{
		Version:   ver,
		Commit:    rev,
		BuildTime: built,
	}
}

func vcsCommit(bi *debug.BuildInfo) string {
	if bi == nil {
		return "unknown"
	}
	var rev string
	var modified bool
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = strings.TrimSpace(s.Value)
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if rev == "" {
		return "unknown"
	}
	if modified && !strings.HasSuffix(rev, "-dirty") {
		rev += "-dirty"
	}
	return rev
}

func readBuildInfo() *debug.BuildInfo {
	info, _ := debug.ReadBuildInfo()
	return info
}

func checkConfig(envFile string) (string, string, error) {
	if envFile != "" {
		c, err := loadConfigFromEnvFile(envFile)
		if err != nil {
			return "", "", err
		}
		return c.summary(), "", nil
	}
	c, err := loadConfig()
	if err != nil {
		return "", "", err
	}
	var hint string
	if !hasAnyConfigEnv(os.LookupEnv) && isReadableRegularFile(defaultEnvFilePath) {
		hint = fmt.Sprintf(
			"note: no gitrelay environment variables are set; validated defaults from the process environment. To validate %s, run: gitrelay check-config --env-file %s",
			defaultEnvFilePath,
			defaultEnvFilePath,
		)
	}
	return c.summary(), hint, nil
}

func runHealthcheck(envFile string) error {
	if envFile != "" {
		addr, err := resolveListenAddrFromEnvFile(envFile)
		if err != nil {
			return err
		}
		return checkHealth(addr)
	}
	return checkHealth(resolveListenAddr())
}

func runCLI(args []string, stdout, stderr io.Writer, info buildInfo, runCheckConfig func(envFile string) (string, string, error), runHealthcheckFn func(envFile string) error, runServer func() error) int {
	parsed, err := parseCommand(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	switch parsed.cmd {
	case cmdHelp:
		fmt.Fprintln(stdout, cliHelp)
		return 0
	case cmdVersion:
		fmt.Fprintln(stdout, info.String())
		return 0
	case cmdCheckConfig:
		if parsed.help {
			fmt.Fprintln(stdout, checkConfigHelp)
			return 0
		}
		summary, hint, err := runCheckConfig(parsed.envFile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			var cfgErr *configError
			if errors.As(err, &cfgErr) {
				return exitCodeConfig
			}
			return 1
		}
		if hint != "" {
			fmt.Fprintln(stderr, hint)
		}
		fmt.Fprintln(stdout, summary)
		return 0
	case cmdHealthcheck:
		if parsed.help {
			fmt.Fprintln(stdout, healthcheckHelp)
			return 0
		}
		if err := runHealthcheckFn(parsed.envFile); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	default:
		if err := runServer(); err != nil {
			var cfgErr *configError
			if errors.As(err, &cfgErr) {
				fmt.Fprintln(stderr, cfgErr)
				return exitCodeConfig
			}
			return 1
		}
		return 0
	}
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	info := resolveBuildInfo(version, commit, buildTime, readBuildInfo())
	var args []string
	if len(os.Args) > 1 {
		args = os.Args[1:]
	}
	os.Exit(runCLI(
		args,
		os.Stdout,
		os.Stderr,
		info,
		checkConfig,
		runHealthcheck,
		func() error {
			err := run(log, info)
			if err != nil {
				log.Error("service stopped", "error", err)
			}
			return err
		},
	))
}

const healthcheckMaxBodyBytes = 16

func checkHealth(listenAddr string) error {
	target, err := healthcheckURL(listenAddr)
	if err != nil {
		return err
	}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(target)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected healthcheck status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, healthcheckMaxBodyBytes))
	if err != nil {
		return fmt.Errorf("read healthcheck body: %w", err)
	}
	if string(body) != "ok\n" {
		return errors.New("unexpected healthcheck body")
	}
	return nil
}

func healthcheckURL(listenAddr string) (string, error) {
	host, port, err := validateListenAddr(listenAddr)
	if err != nil {
		return "", err
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func errAfterShutdown(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

var (
	shutdownTimeout = 30 * time.Second
	listenFn        = net.Listen
)

func run(log *slog.Logger, info buildInfo) error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	client := newUpstreamClient(c.Concurrency, c.EnableReleaseDownload, c.EnableArchiveDownload, c.EnableRawDownload, c.EnableLFS, c.EnableReleaseMetadata)
	defer client.CloseIdleConnections()
	server := &http.Server{
		Addr:              c.Listen,
		Handler:           newHandler(c, handlerOptions{Client: client, Logger: log}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := listenFn("tcp", c.Listen)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Info("service started", "listen", c.Listen, "version", info.Version, "commit", info.Commit, "built", info.BuildTime, "auth_passthrough", c.AuthPassthrough, "push_enabled", c.EnablePush, "git_push_max_bytes", c.GitPushBytes, "release_download_enabled", c.EnableReleaseDownload, "archive_download_enabled", c.EnableArchiveDownload, "raw_download_enabled", c.EnableRawDownload, "lfs_enabled", c.EnableLFS, "release_metadata_enabled", c.EnableReleaseMetadata, "landing_page_enabled", c.EnableLandingPage, "repo_allowlist_enabled", c.RepoPolicy.hasAllowlist(), "repo_blocklist_enabled", c.RepoPolicy.hasBlocklist(), "repo_allowlist_sha256", c.RepoPolicy.allowlistSHA256(), "repo_blocklist_sha256", c.RepoPolicy.blocklistSHA256())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Warn("graceful shutdown timed out; interrupting active streams", "error", err)
			_ = server.Close()
		}
		return errAfterShutdown(<-done)
	}
}
