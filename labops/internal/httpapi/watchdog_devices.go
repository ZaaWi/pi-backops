package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"labops/internal/db"
	"labops/internal/network"
	alarm "labops/internal/watchdog"
)

const maxDeviceClients = 256
const maxWatchdogStates = 1024

func (w *watchdog) bandwidthSamples(now int64, p alarm.Policy, in watchdogInput) []metricSample {
	const rule = "cudy_bandwidth_hog"
	clients, err := connectedClients(in.State, now, p)
	if message := in.Errors[rule]; message != "" {
		err = fmt.Errorf("%s", message)
	}
	top := network.DeviceClient{}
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
		current = metricValue(top.FriendlyName, rate, network.FormatClientRate(top.Mbps), top.Cause(), "api-server")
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

func seedKnownDevices(p *alarm.Policy, clients []network.DeviceClient, now int64) {
	if p.KnownDevices == nil {
		p.KnownDevices = map[string]network.KnownDevice{}
	}
	for _, device := range clients {
		if _, exists := p.KnownDevices[device.MAC]; !exists {
			p.KnownDevices[device.MAC] = network.KnownDevice{MAC: device.MAC, Name: device.FriendlyName, AddedAt: now, WatchPresence: false}
		}
	}
}
func (w *watchdog) deviceSamples(now int64, p alarm.Policy, r WatchdogRule, in watchdogInput) []metricSample {
	clients, err := connectedClients(in.State, now, p)
	if message := in.Errors[r.ID]; message != "" {
		err = fmt.Errorf("%s", message)
	}
	candidates := map[string]bool{}
	online := map[string]network.DeviceClient{}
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
			cause = device.Cause()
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

func applyWatchdogAlarmDefaults(p *alarm.Policy) {
	defaults := alarm.DefaultPolicy()
	for id, r := range p.Rules {
		if r.CooldownSec == 0 {
			r.CooldownSec = defaults.Rules[id].CooldownSec
		}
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
	raw, version, source, err := s.st.Load(ctx, "watchdog")
	if err != nil {
		return err
	}
	p, migrated, err := alarm.Migrate(raw)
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
		clients, err := connectedClients(alarm.Object(state["cudy"]), now, p)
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
		if err := alarm.Validate(p); err != nil {
			return err
		}
		if s.mutations {
			next, _ := json.Marshal(p)
			var before map[string]any
			_ = json.Unmarshal(raw, &before)
			entries := diffDocs(before, alarm.PolicyDoc(p))
			if err = s.st.SaveWithAudit(ctx, "watchdog", next, version+1, "system-migration", reason, entries); err != nil {
				return err
			}
			version++
			source = db.SourceRedis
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
		log.Print("watchdog startup waiting for safe policy migration")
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

func connectedClients(state map[string]any, now int64, p alarm.Policy) ([]network.DeviceClient, error) {
	return network.Clients(state, now, p.KnownDevices)
}
