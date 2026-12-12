package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"time"
)

const maxDeviceClients = 256
const maxWatchdogStates = 1024

type DeviceClient struct {
	MAC             string   `json:"mac"`
	IP              string   `json:"ip"`
	Hostname        string   `json:"hostname"`
	Mbps            *float64 `json:"mbps"`
	Trusted         bool     `json:"trusted"`
	FriendlyName    string   `json:"friendly_name"`
	ConnectionLabel string   `json:"connection_label"`
	RandomizedMAC   bool     `json:"randomized_mac"`
}

const oldBearMAC = "88:A2:9E:3E:2B:71"
const bearMAC = "88:A2:9E:3E:2B:70"

func isRandomizedMAC(mac string) bool {
	parsed, err := normalizeMAC(mac)
	return err == nil && strings.ContainsRune("26AE", rune(parsed[1]))
}

func connectionLabel(mac, connType string) string {
	switch mac {
	case "D4:F7:D5:20:6A:DA", "D8:C4:97:F3:D3:CB", bearMAC, "BC:E0:01:D2:F1:C4":
		return "Wired LAN"
	}
	kind := strings.ToLower(strings.TrimSpace(connType))
	switch {
	case strings.Contains(kind, "wifi"), strings.Contains(kind, "2.4g"), strings.Contains(kind, "5g"):
		return "Cudy Wi-Fi"
	case kind == "wired":
		return "Stonet Wi-Fi"
	default:
		return ""
	}
}

func formatClientRate(mbps *float64) string {
	switch {
	case mbps == nil:
		return "Throughput unavailable"
	case *mbps == 0:
		return "Idle"
	case *mbps < 1:
		return fmt.Sprintf("%.0f kbps", *mbps*1000)
	default:
		return fmt.Sprintf("%.2f Mbps", *mbps)
	}
}

func (d DeviceClient) cause() string {
	parts := []string{"MAC " + d.MAC}
	if d.IP != "" {
		parts = append(parts, "IP "+d.IP)
	}
	if d.ConnectionLabel != "" {
		parts = append(parts, d.ConnectionLabel)
	}
	if d.RandomizedMAC {
		parts = append(parts, "[Randomized MAC]")
	}
	return strings.Join(append(parts, formatClientRate(d.Mbps)), " · ")
}

func normalizeMAC(raw string) (string, error) {
	mac, err := net.ParseMAC(strings.TrimSpace(raw))
	if err != nil || len(mac) != 6 {
		return "", fmt.Errorf("invalid MAC address")
	}
	return strings.ToUpper(mac.String()), nil
}
func deviceText(raw any) string {
	s := strings.Join(strings.Fields(text(raw)), " ")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
func connectedClients(state map[string]any, now int64, p WatchdogPolicy) ([]DeviceClient, error) {
	area := object(state["clients"])
	ts, err := requireNumber(area, "ts")
	if err != nil || ts <= 0 || ts > float64(now+60) || float64(now)-ts > 300 {
		return nil, fmt.Errorf("fresh client snapshot unavailable")
	}
	raw, ok := area["clients"].([]any)
	if !ok {
		return nil, fmt.Errorf("client list missing")
	}
	if _, exists := area["count"]; exists {
		count, err := requireNumber(area, "count")
		if err != nil || count != float64(len(raw)) {
			return nil, fmt.Errorf("client snapshot count mismatch")
		}
	}
	if len(raw) > maxDeviceClients {
		return nil, fmt.Errorf("client snapshot exceeds %d devices", maxDeviceClients)
	}
	unique := map[string]DeviceClient{}
	for _, item := range raw {
		row := object(item)
		status := strings.ToLower(strings.TrimSpace(text(row["status"])))
		if row["connected"] == false || row["online"] == false || status == "offline" || status == "disconnected" {
			continue
		}
		mac, err := normalizeMAC(text(row["mac"]))
		if err != nil {
			return nil, fmt.Errorf("client snapshot has invalid MAC")
		}
		device := DeviceClient{MAC: mac, IP: deviceText(row["ip"]), Hostname: deviceText(row["hostname"])}
		device.ConnectionLabel = connectionLabel(mac, text(row["conn_type"]))
		device.RandomizedMAC = isRandomizedMAC(mac)
		up, e1 := optionalClientRate(row, "up_kbps")
		down, e2 := optionalClientRate(row, "down_kbps")
		if e1 == nil && e2 == nil && up >= 0 && down >= 0 {
			device.Mbps = valuePtr((up + down) / 1000)
		}
		if known, exists := p.KnownDevices[mac]; exists {
			device.Trusted = true
			device.FriendlyName = known.Name
		}
		if device.FriendlyName == "" {
			device.FriendlyName = device.Hostname
		}
		if device.FriendlyName == "" {
			device.FriendlyName = mac
		}
		unique[mac] = device
	}
	out := make([]DeviceClient, 0, len(unique))
	for _, device := range unique {
		out = append(out, device)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out, nil
}
func optionalClientRate(row map[string]any, key string) (float64, error) {
	if row[key] == nil {
		return 0, nil
	}
	return requireNumber(row, key)
}

func (w *watchdog) bandwidthSamples(now int64, p WatchdogPolicy, in watchdogInput) []metricSample {
	const rule = "cudy_bandwidth_hog"
	clients, err := connectedClients(in.State, now, p)
	if message := in.Errors[rule]; message != "" {
		err = fmt.Errorf("%s", message)
	}
	top := DeviceClient{}
	rate := 0.0
	for _, client := range clients {
		if client.Mbps != nil && *client.Mbps > rate {
			top = client
			rate = *client.Mbps
		}
	}
	current := metricValue("clients", 0, "Idle", "No active client traffic", "api-server")
	if err != nil {
		current = unavailable("clients", err.Error())
	} else if top.MAC != "" {
		current = metricValue(top.FriendlyName, rate, formatClientRate(top.Mbps), top.cause(), "api-server")
		current.EntityKey = top.MAC
	}
	out := []metricSample{current}

	// Resolve older incidents even when the busiest client changes.
	prefix := rule + ":"
	active := []string{}
	for key, st := range w.states {
		id, matches := strings.CutPrefix(key, prefix)
		if matches && id != current.EntityKey && id != current.Entity && (st.Severity != "" || st.GapSince != 0 || len(st.Holds) > 0) {
			active = append(active, id)
		}
	}
	sort.Strings(active)
	for _, id := range active {
		name := id
		if device, ok := p.KnownDevices[id]; ok {
			name = device.Name
		} else {
			for _, client := range clients {
				if client.MAC == id {
					name = client.FriendlyName
					break
				}
			}
		}
		s := metricValue(name, 0, "Idle", "No longer the busiest online client", "api-server")
		if err != nil {
			s = unavailable(name, err.Error())
		}
		s.EntityKey = id
		out = append(out, s)
	}
	return out
}

func seedKnownDevices(p *WatchdogPolicy, clients []DeviceClient, now int64) {
	if p.KnownDevices == nil {
		p.KnownDevices = map[string]KnownDevice{}
	}
	for _, device := range clients {
		if _, exists := p.KnownDevices[device.MAC]; !exists {
			p.KnownDevices[device.MAC] = KnownDevice{MAC: device.MAC, Name: device.FriendlyName, AddedAt: now, WatchPresence: false}
		}
	}
}
func (w *watchdog) deviceSamples(now int64, p WatchdogPolicy, r WatchdogRule, in watchdogInput) []metricSample {
	clients, err := connectedClients(in.State, now, p)
	if message := in.Errors[r.ID]; message != "" {
		err = fmt.Errorf("%s", message)
	}
	candidates := map[string]bool{}
	online := map[string]DeviceClient{}
	for _, c := range clients {
		online[c.MAC] = c
		if r.ID == "unknown_device_joined" && !c.Trusted {
			candidates[c.MAC] = true
		}
	}
	if r.ID == "known_device_presence" {
		for mac, known := range p.KnownDevices {
			if known.WatchPresence {
				candidates[mac] = true
			}
		}
	}
	prefix := r.ID + ":"
	for key, st := range w.states {
		if strings.HasPrefix(key, prefix) && (st.Severity != "" || st.GapSince != 0) {
			candidates[strings.TrimPrefix(key, prefix)] = true
		}
	}
	if len(candidates) == 0 {
		candidates["network"] = true
	}
	ids := []string{}
	for id := range candidates {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []metricSample{}
	for _, mac := range ids {
		if err != nil {
			out = append(out, unavailable(mac, err.Error()))
			continue
		}
		if mac == "network" {
			message := "No unrecognized devices connected"
			if r.ID == "known_device_presence" {
				message = "No watched known devices online"
			}
			out = append(out, metricValue(mac, 0, message, message, "api-server"))
			continue
		}
		device, connected := online[mac]
		known, trusted := p.KnownDevices[mac]
		fault := connected && !trusted
		if r.ID == "known_device_presence" {
			fault = connected && trusted && known.WatchPresence
		}
		value := 0.0
		if connected {
			value = 1
		}
		name := mac
		if trusted && known.Name != "" {
			name = known.Name
		}
		cause := fmt.Sprintf("MAC %s disconnected", mac)
		display := name + " offline"
		if connected {
			cause = device.cause()
			display = device.FriendlyName + " online"
			if trusted && r.ID == "unknown_device_joined" {
				cause = "Device is trusted by policy; " + cause
			}
			if r.ID == "known_device_presence" && (!trusted || !known.WatchPresence) {
				cause = "Presence watch removed or disabled; " + cause
			}
		}
		s := metricValue(mac, value, display, cause, "api-server")
		s.Fault = fault
		s.Online = connected
		out = append(out, s)
	}
	return out
}

func applyWatchdogAlarmDefaults(p *WatchdogPolicy) {
	defaults := defaultWatchdogPolicy()
	for id, r := range p.Rules {
		if r.RecoverySec == 0 {
			r.RecoverySec = defaults.Rules[id].RecoverySec
		}
		switch id {
		case "cudy_quota", "cudy_collector_freshness", "sensor_streams_health", "ingestor_rollup_lag":
			if r.DurationSec == 0 {
				r.DurationSec = defaults.Rules[id].DurationSec
			}
		}
		if id == "cudy_quota" {
			for i, c := range r.Conditions {
				if c.Op == "stalled" {
					r.Conditions[i].Enabled = false
					r.Conditions[i].Severity = "info"
				}
			}
		}
		p.Rules[id] = r
	}
	if old, exists := p.KnownDevices[oldBearMAC]; exists {
		if current, ok := p.KnownDevices[bearMAC]; ok {
			current.WatchPresence = old.WatchPresence || current.WatchPresence
			p.KnownDevices[bearMAC] = current
		} else {
			old.MAC = bearMAC
			p.KnownDevices[bearMAC] = old
		}
		delete(p.KnownDevices, oldBearMAC)
	}
	p.NotifySeverities = defaults.NotifySeverities
	p.AlarmDefaultsApplied = true
}

// Older schemas need a complete client snapshot before their new device rules run.
func (s *server) prepareWatchdogPolicy(ctx context.Context) error {
	if s.st == nil {
		return nil
	}
	s.watchdogControlMu.Lock()
	defer s.watchdogControlMu.Unlock()
	raw, version, source, err := s.st.load(ctx, "watchdog")
	if err != nil {
		return err
	}
	p, migrated, err := migrateWatchdogPolicy(raw)
	if err != nil {
		return err
	}
	reason := "Migrate Watchdog v4 backup rules and alarm defaults"
	var previous struct {
		Version int `json:"schema_version"`
	}
	_ = json.Unmarshal(raw, &previous)
	if migrated && previous.Version < 3 {
		reason = "Migrate Watchdog v4 and seed connected trusted devices"
		var state map[string]any
		if err = s.watchdog.getJSON(ctx, "/api/state", &state); err != nil {
			return fmt.Errorf("migration needs client snapshot: %w", err)
		}
		now := time.Now().Unix()
		clients, err := connectedClients(object(state["cudy"]), now, p)
		if err != nil {
			return err
		}
		seedKnownDevices(&p, clients, now)
	}
	updateDefaults := !p.AlarmDefaultsApplied
	if updateDefaults {
		applyWatchdogAlarmDefaults(&p)
	}
	if migrated || updateDefaults {
		if err := validateWatchdogPolicy(p); err != nil {
			return err
		}
		if s.mutations {
			next, _ := json.Marshal(p)
			var before map[string]any
			_ = json.Unmarshal(raw, &before)
			entries := diffDocs(before, policyDoc(p))
			if err = s.st.saveWithAudit(ctx, "watchdog", next, version+1, "system-migration", reason, entries); err != nil {
				return err
			}
			version++
			source = sourceRedis
		}
	}
	s.watchdog.setPolicy(p, version, source)
	return nil
}
func (s *server) initializeWatchdog(ctx context.Context) bool {
	for {
		if ctx.Err() != nil {
			return false
		}
		attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := s.prepareWatchdogPolicy(attempt)
		cancel()
		if err == nil {
			return true
		}
		log.Printf("watchdog startup waiting for safe policy migration: %v", err)
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func (w *watchdog) initializationPending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.initializing
}
