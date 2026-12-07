package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

type channelHandoffDTO struct {
	ID               string `json:"id"`
	ChannelID        string `json:"channel_id"`
	ShareID          string `json:"share_id"`
	PreviewURL       string `json:"preview_url"`
	ParentHandoffID  string `json:"parent_handoff_id,omitempty"`
	RecipientKID     string `json:"recipient_kid,omitempty"`
	Status           string `json:"status"`
	RawStatus        string `json:"raw_status,omitempty"`
	RequiresApproval bool   `json:"requires_approval"`
	BurnOnComplete   bool   `json:"burn_on_complete"`
	LeaseUntil       string `json:"lease_until,omitempty"`
	ResultShareID    string `json:"result_share_id,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
	ExpiresAt        string `json:"expires_at"`
}

func resolveChannelAndToken(chFlag, tokFlag string) (string, string, error) {
	ch := strings.TrimSpace(chFlag)
	if ch == "" {
		ch = strings.TrimSpace(os.Getenv("AGENTGATE_CHANNEL"))
	}
	if ch == "" {
		return "", "", errors.New("channel required (pass --channel or set AGENTGATE_CHANNEL)")
	}
	tok := strings.TrimSpace(tokFlag)
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("AGENTGATE_CHANNEL_TOKEN"))
	}
	if tok == "" {
		return "", "", errors.New("channel token required (pass --token or set AGENTGATE_CHANNEL_TOKEN)")
	}
	return ch, tok, nil
}

func channelAPICall(client *http.Client, method, server, path, token string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	u := strings.TrimRight(server, "/") + path
	req, err := http.NewRequest(method, u, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   string          `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("unexpected response (http %d): %s", resp.StatusCode, string(raw))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !env.Success {
		if env.Error != "" {
			return fmt.Errorf("server error (http %d): %s", resp.StatusCode, env.Error)
		}
		return fmt.Errorf("server returned http %d", resp.StatusCode)
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("parse response data: %w", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// CLI: inbox subcommand
// ---------------------------------------------------------------------------

func runInbox(args []string) {
	if len(args) == 0 {
		printInboxUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		runInboxList(args[1:])
	case "claim":
		runInboxClaim(args[1:])
	case "heartbeat":
		runInboxHeartbeat(args[1:])
	case "complete":
		runInboxComplete(args[1:])
	case "fail":
		runInboxFail(args[1:])
	case "approve":
		runInboxApprove(args[1:])
	case "reject":
		runInboxReject(args[1:])
	case "watch":
		runInboxWatch(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown inbox subcommand: %s\n", args[0])
		printInboxUsage()
		os.Exit(1)
	}
}

func printInboxUsage() {
	fmt.Fprintln(os.Stderr, `Usage: agentgate inbox <subcommand> [options]

Subcommands:
  list      [--channel ch] [--token tok] [--status s] [--mine] [--json]
  claim     [--channel ch] [--token tok] [-o dir] [--from peer] [--lease sec] [--json] <handoff-id>
  heartbeat [--channel ch] [--token tok] --claim-token ct [--lease sec] <handoff-id>
  complete  [--channel ch] [--token tok] --claim-token ct [--result share-id] [--json] <handoff-id>
  fail      [--channel ch] [--token tok] --claim-token ct [--requeue] [--json] <handoff-id>
  approve   [--channel ch] [--token tok] [--json] <handoff-id>
  reject    [--channel ch] [--token tok] [--keep-share] [--json] <handoff-id>
  watch     [--channel ch] [--token tok] [--interval 5s] [--mine] [--once] [-o dir] [--from peer] [--json]

Environment variables:
  AGENTGATE_SERVER         Server base URL (-s)
  AGENTGATE_CHANNEL        Default channel ID (--channel)
  AGENTGATE_CHANNEL_TOKEN  Default channel capability token (--token)`)
}

type inboxListOpts struct {
	Server       string
	Channel      string
	Token        string
	Status       string
	RecipientKID string
	Mine         bool
	Limit        int
	JSONOut      bool
}

func executeInboxList(client *http.Client, opts inboxListOpts) ([]channelHandoffDTO, error) {
	server, err := resolveServer(opts.Server)
	if err != nil {
		return nil, err
	}
	ch, tok, err := resolveChannelAndToken(opts.Channel, opts.Token)
	if err != nil {
		return nil, err
	}
	recipient := opts.RecipientKID
	if opts.Mine && recipient == "" {
		rec, err := loadIdentity()
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, errors.New("--mine requires a local agent identity (`agentgate agent init`)")
		}
		recipient = rec.KID
	}

	q := url.Values{}
	if opts.Status != "" {
		q.Set("status", opts.Status)
	}
	if recipient != "" {
		q.Set("recipient_kid", recipient)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	path := "/api/channels/" + url.PathEscape(ch) + "/handoffs"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}

	var data struct {
		Items []channelHandoffDTO `json:"items"`
	}
	if err := channelAPICall(client, http.MethodGet, server, path, tok, nil, &data); err != nil {
		return nil, err
	}
	return data.Items, nil
}

func runInboxList(args []string) {
	var opts inboxListOpts
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			opts.Server = next()
		case "--channel":
			opts.Channel = next()
		case "--token":
			opts.Token = next()
		case "--status":
			opts.Status = next()
		case "--recipient":
			opts.RecipientKID = next()
		case "--mine":
			opts.Mine = true
		case "--limit":
			opts.Limit, _ = strconv.Atoi(next())
		case "--json":
			opts.JSONOut = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag: %s\n", arg)
			os.Exit(1)
		}
	}
	items, err := executeInboxList(cliHTTPClient, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if opts.JSONOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"items": items})
		return
	}
	if len(items) == 0 {
		fmt.Println("No handoffs found.")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tSHARE\tRECIPIENT\tBURN\tCREATED")
	for _, it := range items {
		rcpt := it.RecipientKID
		if rcpt == "" {
			rcpt = "*"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%s\n", it.ID, it.Status, it.ShareID, rcpt, it.BurnOnComplete, it.CreatedAt)
	}
	tw.Flush()
}

type inboxClaimOpts struct {
	Server          string
	Channel         string
	Token           string
	HandoffID       string
	LeaseSeconds    int64
	OutDir          string
	ExpectedFrom    string
	AllowUnverified bool
	IgnoreExpiry    bool
	Force           bool
	WorkdirBoundary string
	Passphrase      string
	IdentityPass    string
	Master          string
	SkipPull        bool
	JSONOut         bool
}

type inboxClaimResult struct {
	Handoff    channelHandoffDTO `json:"handoff"`
	ClaimToken string            `json:"claim_token"`
	LeaseUntil string            `json:"lease_until"`
	Pull       *pullResult       `json:"pull,omitempty"`
}

func executeInboxClaim(client *http.Client, opts inboxClaimOpts) (*inboxClaimResult, error) {
	server, err := resolveServer(opts.Server)
	if err != nil {
		return nil, err
	}
	ch, tok, err := resolveChannelAndToken(opts.Channel, opts.Token)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.HandoffID) == "" {
		return nil, errors.New("handoff id is required")
	}

	reqBody := map[string]any{}
	if opts.LeaseSeconds > 0 {
		reqBody["lease_seconds"] = opts.LeaseSeconds
	}
	var claimed struct {
		Handoff    channelHandoffDTO `json:"handoff"`
		ClaimToken string            `json:"claim_token"`
		LeaseUntil string            `json:"lease_until"`
	}
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/claim", url.PathEscape(ch), url.PathEscape(opts.HandoffID))
	if err := channelAPICall(client, http.MethodPost, server, path, tok, reqBody, &claimed); err != nil {
		return nil, err
	}

	res := &inboxClaimResult{
		Handoff:    claimed.Handoff,
		ClaimToken: claimed.ClaimToken,
		LeaseUntil: claimed.LeaseUntil,
	}

	if !opts.SkipPull {
		pRes, perr := executePull(client, pullOpts{
			Ref:             claimed.Handoff.ShareID,
			Server:          server,
			OutDir:          opts.OutDir,
			ExpectedFrom:    opts.ExpectedFrom,
			AllowUnverified: opts.AllowUnverified,
			IgnoreExpiry:    opts.IgnoreExpiry,
			Force:           opts.Force,
			WorkdirBoundary: opts.WorkdirBoundary,
			Passphrase:      opts.Passphrase,
			IdentityPass:    opts.IdentityPass,
			Master:          opts.Master,
		})
		if perr != nil {
			// Best-effort release back to pending so a failed pull doesn't stall the lease.
			failPath := fmt.Sprintf("/api/channels/%s/handoffs/%s/fail", url.PathEscape(ch), url.PathEscape(opts.HandoffID))
			_ = channelAPICall(client, http.MethodPost, server, failPath, tok, map[string]any{
				"claim_token": claimed.ClaimToken,
				"requeue":     true,
			}, nil)
			return nil, fmt.Errorf("claimed %s but pull/verify failed (released back to queue): %w", opts.HandoffID, perr)
		}
		res.Pull = pRes
	}
	return res, nil
}

func runInboxClaim(args []string) {
	var opts inboxClaimOpts
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			opts.Server = next()
		case "--channel":
			opts.Channel = next()
		case "--token":
			opts.Token = next()
		case "--lease":
			opts.LeaseSeconds, _ = strconv.ParseInt(next(), 10, 64)
		case "-o", "--out":
			opts.OutDir = next()
		case "--from":
			opts.ExpectedFrom = next()
		case "--allow-unverified":
			opts.AllowUnverified = true
		case "--ignore-expiry":
			opts.IgnoreExpiry = true
		case "--force":
			opts.Force = true
		case "--workdir":
			opts.WorkdirBoundary = next()
		case "-p", "--passphrase":
			opts.Passphrase = next()
		case "--identity-pass":
			opts.IdentityPass = next()
		case "-m", "--master":
			opts.Master = next()
		case "--skip-pull":
			opts.SkipPull = true
		case "--json":
			opts.JSONOut = true
		default:
			if strings.HasPrefix(arg, "-") {
				fmt.Fprintf(os.Stderr, "unknown flag: %s\n", arg)
				os.Exit(1)
			}
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox claim [--channel ch] [--token tok] [-o dir] [--from peer] [--json] <handoff-id>")
		os.Exit(1)
	}
	opts.HandoffID = rest[0]

	res, err := executeInboxClaim(cliHTTPClient, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if opts.JSONOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	fmt.Printf("Claimed:     %s (share=%s)\n", res.Handoff.ID, res.Handoff.ShareID)
	fmt.Printf("Claim Token: %s\n", res.ClaimToken)
	fmt.Printf("Lease Until: %s\n", res.LeaseUntil)
	if res.Pull != nil {
		if res.Pull.Trust.Trusted {
			fmt.Printf("Verified:    YES — trusted peer %q\n", res.Pull.Trust.TrustedName)
		} else {
			fmt.Printf("Verified:    NO — %s\n", res.Pull.Trust.Warning)
		}
		for _, f := range res.Pull.ExtractedFiles {
			fmt.Printf("  extracted: %s (%d bytes)\n", f.RelPath, f.Bytes)
		}
	}
}

func runInboxHeartbeat(args []string) {
	var serverFlag, chFlag, tokFlag, claimTok string
	var leaseSec int64
	var jsonOut bool
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			serverFlag = next()
		case "--channel":
			chFlag = next()
		case "--token":
			tokFlag = next()
		case "--claim-token":
			claimTok = next()
		case "--lease":
			leaseSec, _ = strconv.ParseInt(next(), 10, 64)
		case "--json":
			jsonOut = true
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 || claimTok == "" {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox heartbeat --claim-token <ct> [--lease sec] <handoff-id>")
		os.Exit(1)
	}
	server, err := resolveServer(serverFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ch, tok, err := resolveChannelAndToken(chFlag, tokFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	reqBody := map[string]any{"claim_token": claimTok}
	if leaseSec > 0 {
		reqBody["lease_seconds"] = leaseSec
	}
	var resp struct {
		Handoff    channelHandoffDTO `json:"handoff"`
		LeaseUntil string            `json:"lease_until"`
	}
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/heartbeat", url.PathEscape(ch), url.PathEscape(rest[0]))
	if err := channelAPICall(cliHTTPClient, http.MethodPost, server, path, tok, reqBody, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return
	}
	fmt.Printf("Lease extended for %s until %s\n", resp.Handoff.ID, resp.LeaseUntil)
}

type inboxCompleteOpts struct {
	Server        string
	Channel       string
	Token         string
	HandoffID     string
	ClaimToken    string
	ResultShareID string
	JSONOut       bool
}

type inboxCompleteResult struct {
	Handoff channelHandoffDTO `json:"handoff"`
	Burned  bool              `json:"burned"`
}

func executeInboxComplete(client *http.Client, opts inboxCompleteOpts) (*inboxCompleteResult, error) {
	server, err := resolveServer(opts.Server)
	if err != nil {
		return nil, err
	}
	ch, tok, err := resolveChannelAndToken(opts.Channel, opts.Token)
	if err != nil {
		return nil, err
	}
	if opts.HandoffID == "" || opts.ClaimToken == "" {
		return nil, errors.New("handoff id and --claim-token are required")
	}
	resID := opts.ResultShareID
	if resID != "" {
		parsed, _, _, _ := parseShareRef(resID)
		resID = parsed
	}
	reqBody := map[string]any{"claim_token": opts.ClaimToken}
	if resID != "" {
		reqBody["result_share_id"] = resID
	}
	var out inboxCompleteResult
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/complete", url.PathEscape(ch), url.PathEscape(opts.HandoffID))
	if err := channelAPICall(client, http.MethodPost, server, path, tok, reqBody, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func runInboxComplete(args []string) {
	var opts inboxCompleteOpts
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			opts.Server = next()
		case "--channel":
			opts.Channel = next()
		case "--token":
			opts.Token = next()
		case "--claim-token":
			opts.ClaimToken = next()
		case "--result":
			opts.ResultShareID = next()
		case "--json":
			opts.JSONOut = true
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox complete --claim-token <ct> [--result share-id] <handoff-id>")
		os.Exit(1)
	}
	opts.HandoffID = rest[0]
	out, err := executeInboxComplete(cliHTTPClient, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if opts.JSONOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	fmt.Printf("Completed %s (burned=%v)\n", out.Handoff.ID, out.Burned)
}

func runInboxFail(args []string) {
	var serverFlag, chFlag, tokFlag, claimTok string
	var requeue, jsonOut bool
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			serverFlag = next()
		case "--channel":
			chFlag = next()
		case "--token":
			tokFlag = next()
		case "--claim-token":
			claimTok = next()
		case "--requeue":
			requeue = true
		case "--json":
			jsonOut = true
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 || claimTok == "" {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox fail --claim-token <ct> [--requeue] <handoff-id>")
		os.Exit(1)
	}
	server, err := resolveServer(serverFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ch, tok, err := resolveChannelAndToken(chFlag, tokFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var resp struct {
		Handoff channelHandoffDTO `json:"handoff"`
	}
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/fail", url.PathEscape(ch), url.PathEscape(rest[0]))
	if err := channelAPICall(cliHTTPClient, http.MethodPost, server, path, tok, map[string]any{
		"claim_token": claimTok,
		"requeue":     requeue,
	}, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return
	}
	fmt.Printf("Handoff %s updated -> status=%s\n", resp.Handoff.ID, resp.Handoff.Status)
}

func runInboxApprove(args []string) {
	var serverFlag, chFlag, tokFlag string
	var jsonOut bool
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			serverFlag = next()
		case "--channel":
			chFlag = next()
		case "--token":
			tokFlag = next()
		case "--json":
			jsonOut = true
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox approve [--channel ch] [--token tok] <handoff-id>")
		os.Exit(1)
	}
	server, err := resolveServer(serverFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ch, tok, err := resolveChannelAndToken(chFlag, tokFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var resp struct {
		Handoff channelHandoffDTO `json:"handoff"`
	}
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/approve", url.PathEscape(ch), url.PathEscape(rest[0]))
	if err := channelAPICall(cliHTTPClient, http.MethodPost, server, path, tok, map[string]any{}, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return
	}
	fmt.Printf("Approved %s -> status=%s\n", resp.Handoff.ID, resp.Handoff.Status)
}

func runInboxReject(args []string) {
	var serverFlag, chFlag, tokFlag string
	var keepShare, jsonOut bool
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			serverFlag = next()
		case "--channel":
			chFlag = next()
		case "--token":
			tokFlag = next()
		case "--keep-share":
			keepShare = true
		case "--json":
			jsonOut = true
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentgate inbox reject [--channel ch] [--token tok] [--keep-share] <handoff-id>")
		os.Exit(1)
	}
	server, err := resolveServer(serverFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ch, tok, err := resolveChannelAndToken(chFlag, tokFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var resp struct {
		Handoff      channelHandoffDTO `json:"handoff"`
		ShareRevoked bool              `json:"share_revoked"`
	}
	path := fmt.Sprintf("/api/channels/%s/handoffs/%s/reject", url.PathEscape(ch), url.PathEscape(rest[0]))
	if err := channelAPICall(cliHTTPClient, http.MethodPost, server, path, tok, map[string]any{
		"revoke_share": !keepShare,
	}, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return
	}
	fmt.Printf("Rejected %s (share_revoked=%v)\n", resp.Handoff.ID, resp.ShareRevoked)
}

func runInboxWatch(args []string) {
	var claimOpts inboxClaimOpts
	var mine, once bool
	interval := 5 * time.Second

	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "error: %s requires a value\n", arg)
				os.Exit(1)
			}
			i++
			return args[i]
		}
		switch arg {
		case "-s", "--server":
			claimOpts.Server = next()
		case "--channel":
			claimOpts.Channel = next()
		case "--token":
			claimOpts.Token = next()
		case "--interval":
			d, err := time.ParseDuration(next())
			if err != nil || d < 500*time.Millisecond {
				fmt.Fprintln(os.Stderr, "error: --interval must be a valid duration >= 500ms")
				os.Exit(1)
			}
			interval = d
		case "--mine":
			mine = true
		case "--once":
			once = true
		case "--lease":
			claimOpts.LeaseSeconds, _ = strconv.ParseInt(next(), 10, 64)
		case "-o", "--out":
			claimOpts.OutDir = next()
		case "--from":
			claimOpts.ExpectedFrom = next()
		case "--allow-unverified":
			claimOpts.AllowUnverified = true
		case "--force":
			claimOpts.Force = true
		case "--workdir":
			claimOpts.WorkdirBoundary = next()
		case "--identity-pass":
			claimOpts.IdentityPass = next()
		case "--json":
			claimOpts.JSONOut = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag: %s\n", arg)
			os.Exit(1)
		}
	}

	for {
		items, err := executeInboxList(cliHTTPClient, inboxListOpts{
			Server:  claimOpts.Server,
			Channel: claimOpts.Channel,
			Token:   claimOpts.Token,
			Status:  "pending",
			Mine:    mine,
			Limit:   10,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "watch error: %v\n", err)
			if once {
				os.Exit(1)
			}
			time.Sleep(interval)
			continue
		}
		if len(items) > 0 {
			co := claimOpts
			co.HandoffID = items[0].ID
			res, err := executeInboxClaim(cliHTTPClient, co)
			if err != nil {
				fmt.Fprintf(os.Stderr, "watch claim error: %v\n", err)
				if once {
					os.Exit(1)
				}
			} else {
				if claimOpts.JSONOut {
					enc := json.NewEncoder(os.Stdout)
					_ = enc.Encode(res)
				} else {
					fmt.Printf("[%s] claimed %s (share=%s, claim_token=%s)\n",
						time.Now().UTC().Format(time.RFC3339), res.Handoff.ID, res.Handoff.ShareID, res.ClaimToken)
				}
				if once {
					return
				}
			}
		} else if once {
			return
		}
		time.Sleep(interval)
	}
}
