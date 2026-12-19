package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/monsterxx03/tachi/config"
)

// Report is a READ-ONLY snapshot of this machine's embedded tailnet node, for
// `tachi tailnet` / `tachi-headless tailnet`. Nothing here takes the lock or starts a
// node: a host that is not running is reported as not running, and a stale file left
// by a dead host is not mistaken for a live one.
type Report struct {
	Enabled    bool      `json:"enabled"`
	Hostname   string    `json:"hostname,omitempty"`
	ControlURL string    `json:"control_url,omitempty"`
	AuthKeySet bool      `json:"auth_key_set"`
	Running    bool      `json:"running"`
	HostPID    int       `json:"host_pid,omitempty"`
	IPs        []string  `json:"ips,omitempty"`
	Forwards   []Forward `json:"forwards,omitempty"`
	// BackendState and Peers come from the host's loopback LocalAPI; empty when the
	// host is not running or did not answer.
	BackendState string `json:"backend_state,omitempty"`
	Peers        []Peer `json:"peers,omitempty"`
	// Error explains why part of the report is missing (an unreadable published file,
	// the local API not answering). It is NOT "the feature is off".
	Error string `json:"error,omitempty"`
}

// Peer is one tailnet device as the host's status reports it.
type Peer struct {
	Hostname string   `json:"hostname"`
	OS       string   `json:"os,omitempty"`
	IPs      []string `json:"ips,omitempty"`
	Online   bool     `json:"online"`
	// Path is how traffic reaches the peer: "direct <addr>" (UDP to the peer),
	// "peer-relay <addr>" (relayed through another tailnet node, e.g. hostkvm), or
	// "derp <region>" (Tailscale's DERP relay). Empty while the peer is offline.
	Path string `json:"path,omitempty"`
	// LatencyMS is a disco ping round trip measured from the hosting node to this
	// peer, in milliseconds. Zero when the peer is offline or the ping did not answer.
	LatencyMS float64 `json:"latency_ms,omitempty"`
}

const (
	localAPIStatusPath = "/localapi/v0/status"
	localAPIPingPath   = "/localapi/v0/ping"
	localAPIHeader     = "Sec-Tailscale"
	localAPIHeaderVal  = "localapi"
	localAPITimeout    = 2 * time.Second
	// localAPIPingTimeout bounds ONE peer latency measurement: a peer that does not
	// answer is shown without a latency rather than holding the whole report.
	localAPIPingTimeout = 2 * time.Second
	maxLocalAPIBody     = 1 << 20
)

// ReadReport builds the status view from the config and whatever the hosting process
// has published. It never fails: whatever cannot be read goes into Error.
func ReadReport(ctx context.Context, cfg *config.Config) Report {
	var rep Report
	if cfg == nil {
		return rep
	}
	rep.Enabled = cfg.Tailnet.Enabled
	rep.AuthKeySet = strings.TrimSpace(cfg.Tailnet.AuthKey) != ""
	rep.ControlURL = strings.TrimSpace(cfg.Tailnet.ControlURL)
	rep.Hostname = defaultHostname(cfg.Tailnet.Hostname)
	rep.Forwards = ForwardsFromConfig(cfg)
	if !rep.Enabled {
		return rep
	}

	info, err := readLocalInfo(config.TailnetDir())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return rep
	case err != nil:
		rep.Error = "published host info is unusable: " + err.Error()
		return rep
	}
	if !pidAlive(info.PID) {
		// The file is left behind by a host that is gone; reporting its addresses as
		// current would be a lie.
		return rep
	}
	rep.Running = true
	rep.HostPID = info.PID
	if info.Hostname != "" {
		rep.Hostname = info.Hostname
	}
	rep.IPs = append([]string(nil), info.IPs...)

	st, err := queryLocalAPI(ctx, info)
	if err != nil {
		rep.Error = err.Error()
		return rep
	}
	if st.BackendState != "" {
		rep.BackendState = st.BackendState
	}
	if len(st.TailscaleIPs) > 0 {
		rep.IPs = append([]string(nil), st.TailscaleIPs...)
	}
	rep.Peers = peersFromStatus(st)
	rep.measureLatencies(ctx, info)
	return rep
}

// measureLatencies pings every ONLINE peer through the host's LocalAPI (one disco
// ping each, in parallel). A peer that does not answer simply keeps LatencyMS = 0.
func (r *Report) measureLatencies(ctx context.Context, info *localInfo) {
	var wg sync.WaitGroup
	for i := range r.Peers {
		p := &r.Peers[i]
		if !p.Online {
			continue
		}
		ip := firstPingIP(p.IPs)
		if ip == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ms, err := pingPeer(ctx, info, ip); err == nil {
				p.LatencyMS = ms
			}
		}()
	}
	wg.Wait()
}

// firstPingIP picks the address to ping: the IPv4 one when there is one.
func firstPingIP(ips []string) string {
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil && ip.To4() != nil {
			return s
		}
	}
	if len(ips) > 0 {
		return ips[0]
	}
	return ""
}

// pingPeer asks the host's LocalAPI for one disco ping to ip and returns the round
// trip in milliseconds.
func pingPeer(ctx context.Context, info *localInfo, ip string) (float64, error) {
	rctx, cancel := context.WithTimeout(ctx, localAPIPingTimeout)
	defer cancel()
	q := url.Values{"ip": {ip}, "type": {"disco"}}
	req, err := http.NewRequestWithContext(rctx, http.MethodPost,
		"http://"+info.Addr+localAPIPingPath+"?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.SetBasicAuth("", info.LocalAPICred)
	req.Header.Set(localAPIHeader, localAPIHeaderVal)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("ping %s: %s", ip, resp.Status)
	}
	var res struct {
		Err            string  `json:"Err"`
		LatencySeconds float64 `json:"LatencySeconds"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLocalAPIBody)).Decode(&res); err != nil {
		return 0, err
	}
	if res.Err != "" {
		return 0, errors.New(res.Err)
	}
	if res.LatencySeconds <= 0 {
		return 0, errors.New("no latency in ping answer")
	}
	return res.LatencySeconds * 1000, nil
}

// localAPIStatus is the part of ipnstate.Status this command reads. Declared here
// rather than importing the whole status type: the JSON field names are the contract
// with tsnet's LocalAPI, and the command only prints them.
type localAPIStatus struct {
	BackendState string                  `json:"BackendState"`
	TailscaleIPs []string                `json:"TailscaleIPs"`
	Peer         map[string]localAPIPeer `json:"Peer"`
}

type localAPIPeer struct {
	HostName     string   `json:"HostName"`
	OS           string   `json:"OS"`
	TailscaleIPs []string `json:"TailscaleIPs"`
	Online       bool     `json:"Online"`
	// CurAddr is the direct UDP endpoint in use (empty when the path is not direct).
	CurAddr string `json:"CurAddr"`
	// PeerRelay is the peer relay endpoint in use ("ip:port:vni:vni"); set only
	// when the chosen path is a peer relay. This is the one that says traffic goes
	// through another tailnet node like hostkvm.
	PeerRelay string `json:"PeerRelay"`
	// Relay is the peer's home DERP region code. It is ALWAYS set once the peer is
	// known, whether or not DERP is the path — so it must not be read as "the path is
	// DERP": only when both CurAddr and PeerRelay are empty does traffic fall back
	// to it.
	Relay string `json:"Relay"`
}

func peersFromStatus(st *localAPIStatus) []Peer {
	if st == nil || len(st.Peer) == 0 {
		return nil
	}
	out := make([]Peer, 0, len(st.Peer))
	for _, p := range st.Peer {
		path := ""
		if p.Online {
			switch {
			case p.CurAddr != "":
				path = "direct " + p.CurAddr
			case p.PeerRelay != "":
				path = "peer-relay " + p.PeerRelay
			case p.Relay != "":
				path = "derp " + p.Relay
			}
		}
		out = append(out, Peer{
			Hostname: p.HostName,
			OS:       p.OS,
			IPs:      append([]string(nil), p.TailscaleIPs...),
			Online:   p.Online,
			Path:     path,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

// queryLocalAPI asks the hosting process for its status over the loopback LocalAPI that
// tsnet serves beside the SOCKS proxy. The credential is the one published in
// tailnet.json (Basic auth password + the Sec-Tailscale header).
func queryLocalAPI(ctx context.Context, info *localInfo) (*localAPIStatus, error) {
	if info.LocalAPICred == "" {
		return nil, errors.New("the host did not publish a local API credential (older host binary?)")
	}
	rctx, cancel := context.WithTimeout(ctx, localAPITimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, "http://"+info.Addr+localAPIStatusPath, nil)
	if err != nil {
		return nil, fmt.Errorf("local API request: %w", err)
	}
	req.SetBasicAuth("", info.LocalAPICred)
	req.Header.Set(localAPIHeader, localAPIHeaderVal)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("local API: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("local API: %s", resp.Status)
	}
	var st localAPIStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLocalAPIBody)).Decode(&st); err != nil {
		return nil, fmt.Errorf("local API answer: %w", err)
	}
	return &st, nil
}

// pidAlive reports whether pid names a live process on this machine. EPERM means the
// process exists but belongs to someone else, which still counts as alive.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// WriteText renders the report for a terminal: one section for the machine's own node
// and one table of its tailnet peers. Credentials and proxy addresses are never
// printed — only whether an auth key is configured.
func (r Report) WriteText(w io.Writer) {
	if !r.Enabled {
		fmt.Fprintln(w, "Embedded tailnet: disabled (set tailnet.enabled in config.yaml to join)")
		return
	}
	fmt.Fprintln(w, "Embedded tailnet: enabled")
	fmt.Fprintf(w, "  device:    %s\n", r.Hostname)
	if r.ControlURL != "" {
		fmt.Fprintf(w, "  control:   %s\n", r.ControlURL)
	} else {
		fmt.Fprintln(w, "  control:   default (Tailscale)")
	}
	if r.AuthKeySet {
		fmt.Fprintln(w, "  auth key:  configured")
	} else {
		fmt.Fprintln(w, "  auth key:  not set")
	}
	if r.Running {
		fmt.Fprintf(w, "  state:     running (pid %d)\n", r.HostPID)
	} else {
		fmt.Fprintln(w, "  state:     not running on this machine")
	}
	if len(r.IPs) > 0 {
		fmt.Fprintf(w, "  addresses: %s\n", strings.Join(r.IPs, ", "))
	} else if r.Running {
		fmt.Fprintln(w, "  addresses: none yet (the node has not joined the tailnet)")
	}
	if len(r.Forwards) > 0 {
		parts := make([]string, 0, len(r.Forwards))
		for _, f := range r.Forwards {
			parts = append(parts, fmt.Sprintf("%d -> %s", f.Port, f.Target))
		}
		fmt.Fprintf(w, "  exposed:   %s\n", strings.Join(parts, ", "))
	}
	if r.BackendState != "" {
		fmt.Fprintf(w, "  backend:   %s\n", r.BackendState)
	}
	if r.Error != "" {
		fmt.Fprintf(w, "  note:      %s\n", r.Error)
	}
	if !r.Running || len(r.Peers) == 0 {
		return
	}
	fmt.Fprintf(w, "\nPeers (%d):\n", len(r.Peers))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tSTATE\tLATENCY\tPATH\tADDRESSES")
	for _, p := range r.Peers {
		state := "offline"
		if p.Online {
			state = "online"
		}
		path := p.Path
		if path == "" {
			path = "-"
		}
		latency := "-"
		if p.Online && p.LatencyMS > 0 {
			latency = fmt.Sprintf("%.1fms", p.LatencyMS)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", p.Hostname, state, latency, path, strings.Join(p.IPs, ", "))
	}
	_ = tw.Flush()
}
