package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var supportedMCPClients = []string{"antigravity", "claude", "codex", "opencode", "cursor"}

type mcpSetupOpts struct {
	Clients      []string
	Server       string
	Channel      string
	Token        string
	Workdir      string
	Name         string
	Home         string
	BinPath      string
	TrustEntries []string // "name=agpub1:..."
	Pair         bool
	DryRun       bool
	JSONOut      bool
	// UserHome overrides os.UserHomeDir() in tests.
	UserHome string
}

type mcpSetupClientResult struct {
	Client       string   `json:"client"`
	AgentID      string   `json:"agent_id"`
	KID          string   `json:"kid"`
	PublicCard   string   `json:"public_card"`
	AgentHome    string   `json:"agent_home"`
	ConfigPath   string   `json:"config_path"`
	Workdir      string   `json:"workdir"`
	CreatedIdent bool     `json:"created_identity"`
	TrustedAdded []string `json:"trusted_added,omitempty"`
	DryRun       bool     `json:"dry_run,omitempty"`
}

func runMCPSetup(args []string) {
	opts, err := parseMCPSetupArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	results, err := executeMCPSetup(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if opts.JSONOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"configured": results})
		return
	}

	for i, r := range results {
		if i > 0 {
			fmt.Println()
		}
		prefix := "Configured"
		if r.DryRun {
			prefix = "[dry-run] Would configure"
		}
		fmt.Printf("%s MCP for %s:\n", prefix, r.Client)
		fmt.Printf("  Config file:  %s\n", r.ConfigPath)
		fmt.Printf("  Agent home:   %s\n", r.AgentHome)
		fmt.Printf("  Workdir:      %s\n", r.Workdir)
		fmt.Printf("  Agent ID:     %s (kid=%s)\n", r.AgentID, r.KID)
		if r.PublicCard != "" {
			fmt.Printf("  Public Card:  %s\n", r.PublicCard)
		}
		if len(r.TrustedAdded) > 0 {
			fmt.Printf("  Trusted:      %s\n", strings.Join(r.TrustedAdded, ", "))
		}
	}
	if !opts.DryRun {
		fmt.Println("\nRestart your agent client to load the `agentgate` MCP tools, then ask it to run `agentgate_whoami`.")
		if len(results) == 1 && results[0].PublicCard != "" {
			fmt.Printf("To trust this agent from another agent, pass:\n  --trust %s=%s\n", results[0].AgentID, results[0].PublicCard)
		}
	}
}

func printMCPSetupUsage() {
	fmt.Fprintln(os.Stderr, `Usage: agentgate mcp setup [options]

Automatically initializes a per-agent identity, writes/merges MCP config for your
coding agent client(s), and optionally trusts peer public cards.

Options:
  --client <list>      antigravity, claude, codex, opencode, cursor, or auto (default: auto)
  -s, --server <url>   AgentGate server URL (or AGENTGATE_SERVER; required)
  --channel <ch>       Default channel ID (or AGENTGATE_CHANNEL)
  --token <tok>        Scoped channel capability token (or AGENTGATE_CHANNEL_TOKEN)
  --workdir <dir>      Workspace sandbox directory for MCP push/pull (default: cwd)
  --name <id>          Agent identity name (single-client mode; default: client name)
  --home <dir>         Custom AGENTGATE_HOME (single-client mode; default: ~/.agentgate-<client>)
  --bin <path>         Path to agentgate binary (default: current executable)
  --trust <name=card>  Add trusted peer agpub1:... card (repeatable)
  --pair               When configuring 2+ local clients at once, mutually trust each other
  --dry-run            Preview changes without writing any files
  --json               Output structured JSON (never prints tokens or private keys)`)
}

func parseMCPSetupArgs(args []string) (mcpSetupOpts, error) {
	var opts mcpSetupOpts
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", arg)
			}
			i++
			return args[i], nil
		}
		switch arg {
		case "-h", "--help":
			printMCPSetupUsage()
			os.Exit(0)
		case "--client", "-c":
			v, err := next()
			if err != nil {
				return opts, err
			}
			for _, part := range strings.Split(v, ",") {
				if p := strings.TrimSpace(strings.ToLower(part)); p != "" {
					opts.Clients = append(opts.Clients, p)
				}
			}
		case "-s", "--server":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Server = v
		case "--channel":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Channel = v
		case "--token":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Token = v
		case "--workdir":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Workdir = v
		case "--name":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Name = v
		case "--home":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.Home = v
		case "--bin":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.BinPath = v
		case "--trust":
			v, err := next()
			if err != nil {
				return opts, err
			}
			opts.TrustEntries = append(opts.TrustEntries, v)
		case "--pair":
			opts.Pair = true
		case "--dry-run":
			opts.DryRun = true
		case "--json":
			opts.JSONOut = true
		default:
			return opts, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	return opts, nil
}

func clientConfigPath(userHome, client string) (string, error) {
	switch client {
	case "antigravity":
		return filepath.Join(userHome, ".gemini", "config", "mcp_config.json"), nil
	case "claude":
		return filepath.Join(userHome, ".claude.json"), nil
	case "codex":
		return filepath.Join(userHome, ".codex", "config.toml"), nil
	case "opencode":
		return filepath.Join(userHome, ".config", "opencode", "opencode.json"), nil
	case "cursor":
		return filepath.Join(userHome, ".cursor", "mcp.json"), nil
	default:
		return "", fmt.Errorf("unsupported client %q (supported: %s, auto)", client, strings.Join(supportedMCPClients, ", "))
	}
}

func detectInstalledClients(userHome string) []string {
	markers := map[string][]string{
		"antigravity": {filepath.Join(userHome, ".gemini", "config"), filepath.Join(userHome, ".gemini", "antigravity-cli")},
		"claude":      {filepath.Join(userHome, ".claude"), filepath.Join(userHome, ".claude.json")},
		"codex":       {filepath.Join(userHome, ".codex")},
		"opencode":    {filepath.Join(userHome, ".config", "opencode")},
		"cursor":      {filepath.Join(userHome, ".cursor")},
	}
	var found []string
	for _, c := range supportedMCPClients {
		for _, m := range markers[c] {
			if _, err := os.Stat(m); err == nil {
				found = append(found, c)
				break
			}
		}
	}
	return found
}

func executeMCPSetup(opts mcpSetupOpts) ([]mcpSetupClientResult, error) {
	server, err := resolveServer(opts.Server)
	if err != nil {
		return nil, err
	}
	channel := strings.TrimSpace(opts.Channel)
	if channel == "" {
		channel = strings.TrimSpace(os.Getenv("AGENTGATE_CHANNEL"))
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("AGENTGATE_CHANNEL_TOKEN"))
	}
	if channel != "" && token == "" {
		return nil, errors.New("--token (or AGENTGATE_CHANNEL_TOKEN) is required when --channel is set")
	}

	userHome := opts.UserHome
	if userHome == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		userHome = h
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve workdir: %w", err)
		}
		workdir = wd
	}
	absWorkdir, err := filepath.Abs(workdir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir: %w", err)
	}

	binPath := strings.TrimSpace(opts.BinPath)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve agentgate executable: %w", err)
		}
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = resolved
		}
		binPath = exe
	}

	// Resolve client list.
	clients := opts.Clients
	if len(clients) == 0 {
		clients = []string{"auto"}
	}
	var resolvedClients []string
	seenClient := make(map[string]bool)
	for _, c := range clients {
		if c == "auto" {
			detected := detectInstalledClients(userHome)
			if len(detected) == 0 {
				return nil, fmt.Errorf("no supported agent clients detected under %s; specify --client (%s)", userHome, strings.Join(supportedMCPClients, "|"))
			}
			for _, d := range detected {
				if !seenClient[d] {
					seenClient[d] = true
					resolvedClients = append(resolvedClients, d)
				}
			}
			continue
		}
		if _, err := clientConfigPath(userHome, c); err != nil {
			return nil, err
		}
		if !seenClient[c] {
			seenClient[c] = true
			resolvedClients = append(resolvedClients, c)
		}
	}

	if len(resolvedClients) > 1 && (opts.Home != "" || opts.Name != "") {
		return nil, errors.New("--home and --name can only be used when configuring a single client")
	}

	// Parse --trust entries upfront before touching disk.
	type trustSpec struct {
		name string
		card string
	}
	var extraTrust []trustSpec
	for _, raw := range opts.TrustEntries {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 || idx >= len(raw)-1 {
			return nil, fmt.Errorf("invalid --trust %q (expected format: <name>=<agpub1:...>)", raw)
		}
		name := strings.TrimSpace(raw[:idx])
		card := strings.TrimSpace(raw[idx+1:])
		if _, err := decodePublicCard(card); err != nil {
			return nil, fmt.Errorf("invalid --trust card for %q: %w", name, err)
		}
		extraTrust = append(extraTrust, trustSpec{name: name, card: card})
	}

	prevEnvHome, hadEnvHome := os.LookupEnv("AGENTGATE_HOME")
	restoreEnvHome := func() {
		if hadEnvHome {
			_ = os.Setenv("AGENTGATE_HOME", prevEnvHome)
		} else {
			_ = os.Unsetenv("AGENTGATE_HOME")
		}
	}
	defer restoreEnvHome()

	results := make([]mcpSetupClientResult, 0, len(resolvedClients))
	for _, client := range resolvedClients {
		cfgPath, err := clientConfigPath(userHome, client)
		if err != nil {
			return nil, err
		}
		agentHome := opts.Home
		if agentHome == "" {
			agentHome = filepath.Join(userHome, ".agentgate-"+client)
		}
		agentName := strings.TrimSpace(opts.Name)
		if agentName == "" {
			agentName = client
		}

		res := mcpSetupClientResult{
			Client:     client,
			AgentID:    agentName,
			AgentHome:  agentHome,
			ConfigPath: cfgPath,
			Workdir:    absWorkdir,
			DryRun:     opts.DryRun,
		}

		_ = os.Setenv("AGENTGATE_HOME", agentHome)
		existing, err := loadIdentity()
		if err != nil {
			return nil, fmt.Errorf("load identity for %s: %w", client, err)
		}
		if existing != nil {
			res.AgentID = existing.AgentID
			res.KID = existing.KID
			card, err := encodePublicCard(publicCard{
				Name:    existing.AgentID,
				KID:     existing.KID,
				SignPub: existing.SignPub,
				EncPub:  existing.EncPub,
			})
			if err != nil {
				return nil, err
			}
			res.PublicCard = card
		} else if !opts.DryRun {
			rec, card, err := initAgentIdentity(agentName, "", false)
			if err != nil {
				return nil, fmt.Errorf("init identity for %s: %w", client, err)
			}
			res.AgentID = rec.AgentID
			res.KID = rec.KID
			res.PublicCard = card
			res.CreatedIdent = true
		} else {
			res.CreatedIdent = true
		}

		if !opts.DryRun {
			for _, ts := range extraTrust {
				if _, err := addTrustedPeer(ts.name, ts.card); err != nil {
					return nil, fmt.Errorf("add trusted peer %q for %s: %w", ts.name, client, err)
				}
				res.TrustedAdded = append(res.TrustedAdded, ts.name)
			}

			envMap := map[string]string{
				"AGENTGATE_SERVER": server,
				"AGENTGATE_HOME":   agentHome,
			}
			if channel != "" {
				envMap["AGENTGATE_CHANNEL"] = channel
			}
			if token != "" {
				envMap["AGENTGATE_CHANNEL_TOKEN"] = token
			}
			if err := writeClientMCPConfig(client, cfgPath, binPath, absWorkdir, envMap); err != nil {
				return nil, fmt.Errorf("write %s config (%s): %w", client, cfgPath, err)
			}
		} else {
			for _, ts := range extraTrust {
				res.TrustedAdded = append(res.TrustedAdded, ts.name)
			}
		}

		results = append(results, res)
	}

	// Optional mutual trust pairing across all local clients configured in this run.
	if opts.Pair && len(results) >= 2 && !opts.DryRun {
		for i := range results {
			_ = os.Setenv("AGENTGATE_HOME", results[i].AgentHome)
			for j := range results {
				if i == j {
					continue
				}
				if _, err := addTrustedPeer(results[j].AgentID, results[j].PublicCard); err != nil {
					return nil, fmt.Errorf("pair %s -> %s: %w", results[i].Client, results[j].Client, err)
				}
				results[i].TrustedAdded = append(results[i].TrustedAdded, results[j].AgentID)
			}
		}
	}

	return results, nil
}

func writeClientMCPConfig(client, cfgPath, binPath, workdir string, envMap map[string]string) error {
	switch client {
	case "antigravity", "claude", "cursor":
		return upsertJSONMCPServer(cfgPath, "mcpServers", "agentgate", map[string]any{
			"command": binPath,
			"args":    []string{"mcp", "--workdir", workdir},
			"env":     envMap,
		})
	case "opencode":
		return upsertJSONMCPServer(cfgPath, "mcp", "agentgate", map[string]any{
			"type":        "local",
			"command":     []string{binPath, "mcp", "--workdir", workdir},
			"environment": envMap,
		})
	case "codex":
		return upsertCodexTOMLMCP(cfgPath, binPath, workdir, envMap)
	default:
		return fmt.Errorf("unsupported client %q", client)
	}
}

// upsertJSONMCPServer merges entry into root[containerKey][serverName] while
// preserving all unrelated top-level keys and sibling MCP servers. Empty or
// non-existent files start as `{}`. Written atomically with mode 0600.
func upsertJSONMCPServer(cfgPath, containerKey, serverName string, entry map[string]any) error {
	root := map[string]any{}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &root); err != nil {
			return fmt.Errorf("parse existing JSON %s: %w", cfgPath, err)
		}
	}

	container, ok := root[containerKey].(map[string]any)
	if !ok || container == nil {
		container = map[string]any{}
	}
	container[serverName] = entry
	root[containerKey] = container
	return writeJSONAtomic(cfgPath, root)
}

// upsertCodexTOMLMCP cleanly replaces or appends [mcp_servers.agentgate] and
// [mcp_servers.agentgate.env] in ~/.codex/config.toml without modifying any
// other TOML sections. Written atomically with mode 0600.
func upsertCodexTOMLMCP(cfgPath, binPath, workdir string, envMap map[string]string) error {
	var existing string
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else {
		existing = string(raw)
	}

	// Strip any prior [mcp_servers.agentgate] or [mcp_servers.agentgate.env] sections.
	var kept []string
	skipping := false
	for _, line := range strings.Split(existing, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if trimmed == "[mcp_servers.agentgate]" || trimmed == "[mcp_servers.agentgate.env]" {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	base := strings.TrimRight(strings.Join(kept, "\n"), "\n\r ")

	var sb strings.Builder
	if base != "" {
		sb.WriteString(base)
		sb.WriteString("\n\n")
	}
	sb.WriteString("[mcp_servers.agentgate]\n")
	fmt.Fprintf(&sb, "command = %q\n", binPath)
	fmt.Fprintf(&sb, "args = [%q, %q, %q]\n", "mcp", "--workdir", workdir)
	sb.WriteString("\n[mcp_servers.agentgate.env]\n")
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "%s = %q\n", k, envMap[k])
	}

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return err
	}
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}
