package network

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
)

type KnownDevice struct {
	MAC           string `json:"mac"`
	Name          string `json:"name"`
	WatchPresence bool   `json:"watch_presence"`
	AddedAt       int64  `json:"added_at"`
}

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

func IsRandomizedMAC(mac string) bool {
	parsed, err := NormalizeMAC(mac)
	return err == nil && strings.ContainsRune("26AE", rune(parsed[1]))
}

func ConnectionLabel(mac, connType string) string {
	kind := strings.ToLower(strings.TrimSpace(connType))
	switch {
	case strings.Contains(kind, "wifi"), strings.Contains(kind, "2.4g"), strings.Contains(kind, "5g"):
		return "Cudy Wi-Fi"
	case kind == "wired":
		return "Wired LAN"
	default:
		return ""
	}
}

func FormatClientRate(mbps *float64) string {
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

func (d DeviceClient) Cause() string {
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
	return strings.Join(append(parts, FormatClientRate(d.Mbps)), " · ")
}

func NormalizeMAC(raw string) (string, error) {
	mac, err := net.ParseMAC(strings.TrimSpace(raw))
	if err != nil || len(mac) != 6 {
		return "", fmt.Errorf("invalid MAC address")
	}
	return strings.ToUpper(mac.String()), nil
}
func deviceText(raw any) string {
	if raw == nil {
		return ""
	}
	s := strings.Join(strings.Fields(fmt.Sprint(raw)), " ")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
func Clients(state map[string]any, now int64, knownDevices map[string]KnownDevice) ([]DeviceClient, error) {
	area, _ := state["clients"].(map[string]any)
	ts, err := RequireNumber(area, "ts")
	if err != nil || ts <= 0 || ts > float64(now+60) || float64(now)-ts > 300 {
		return nil, fmt.Errorf("fresh client snapshot unavailable")
	}
	raw, ok := area["clients"].([]any)
	if !ok {
		return nil, fmt.Errorf("client list missing")
	}
	if _, exists := area["count"]; exists {
		count, err := RequireNumber(area, "count")
		if err != nil || count != float64(len(raw)) {
			return nil, fmt.Errorf("client snapshot count mismatch")
		}
	}
	if len(raw) > maxDeviceClients {
		return nil, fmt.Errorf("client snapshot exceeds %d devices", maxDeviceClients)
	}
	unique := map[string]DeviceClient{}
	for _, item := range raw {
		row, _ := item.(map[string]any)
		status := strings.ToLower(strings.TrimSpace(fmt.Sprint(row["status"])))
		if row["connected"] == false || row["online"] == false || status == "offline" || status == "disconnected" {
			continue
		}
		mac, err := NormalizeMAC(fmt.Sprint(row["mac"]))
		if err != nil {
			return nil, fmt.Errorf("client snapshot has invalid MAC")
		}
		device := DeviceClient{MAC: mac, IP: deviceText(row["ip"]), Hostname: deviceText(row["hostname"])}
		device.ConnectionLabel = ConnectionLabel(mac, fmt.Sprint(row["conn_type"]))
		device.RandomizedMAC = IsRandomizedMAC(mac)
		up, e1 := optionalClientRate(row, "up_kbps")
		down, e2 := optionalClientRate(row, "down_kbps")
		if e1 == nil && e2 == nil && up >= 0 && down >= 0 {
			device.Mbps = new((up + down) / 1000)
		}
		if known, exists := knownDevices[mac]; exists {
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
	return RequireNumber(row, key)
}

func RequireNumber(m map[string]any, key string) (float64, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, fmt.Errorf("missing %s", key)
	}
	var v float64
	var err error
	switch n := raw.(type) {
	case float64:
		v = n
	case int:
		v = float64(n)
	case int64:
		v = float64(n)
	case json.Number:
		v, err = n.Float64()
	case string:
		v, err = strconv.ParseFloat(n, 64)
	default:
		err = fmt.Errorf("not a number")
	}
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return v, nil
}

const maxDeviceClients = 256
