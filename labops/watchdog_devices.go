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
	MAC          string   `json:"mac"`
	IP           string   `json:"ip"`
	Hostname     string   `json:"hostname"`
	Mbps         *float64 `json:"mbps"`
	Trusted      bool     `json:"trusted"`
	FriendlyName string   `json:"friendly_name"`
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
		for _, key := range []string{"connected", "online"} {
			if row[key] == false {
				goto nextClient
			}
		}
		if status := strings.ToLower(text(row["status"])); status == "offline" || status == "disconnected" {
			continue
		}
		{
			mac, err := normalizeMAC(text(row["mac"]))
			if err != nil {
				return nil, fmt.Errorf("client snapshot has invalid MAC")
			}
			device := DeviceClient{MAC: mac, IP: deviceText(row["ip"]), Hostname: deviceText(row["hostname"])}
			up, e1 := requireNumber(row, "up_kbps")
			down, e2 := requireNumber(row, "down_kbps")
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
	nextClient:
	}
	out := make([]DeviceClient, 0, len(unique))
	for _, device := range unique {
		out = append(out, device)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out, nil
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
			rate := "unavailable"
			if device.Mbps != nil {
				rate = fmt.Sprintf("%.2f", *device.Mbps)
			}
			cause = fmt.Sprintf("MAC %s · IP %s · hostname %s · %s Mbps", mac, device.IP, device.Hostname, rate)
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
		out = append(out, s)
	}
	return out
}

// Migration must commit a fresh seeding snapshot before either new rule runs.
// Failed API reads/commits leave evaluation paused and are retried on startup.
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
	p, migrate, err := migrateWatchdogPolicy(raw)
	if err != nil {
		return err
	}
	if migrate {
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
		if err := validateWatchdogPolicy(p); err != nil {
			return err
		}
		if s.mutations {
			next, _ := json.Marshal(p)
			var before map[string]any
			_ = json.Unmarshal(raw, &before)
			entries := diffDocs(before, policyDoc(p))
			if err = s.st.saveWithAudit(ctx, "watchdog", next, version+1, "system-migration", "Migrate Watchdog v3 and seed connected trusted devices", entries); err != nil {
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
