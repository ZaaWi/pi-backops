package runtimes

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const AllowedSendersKey = "allowed-senders.json"

var SignalNumberRE = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

type AllowedSender struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Number  string `json:"number"`
	Enabled bool   `json:"enabled"`
}

type AllowedSendersDocument struct {
	Version int             `json:"version"`
	Senders []AllowedSender `json:"senders"`
}

type SenderView struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Masked  string `json:"masked"`
	Enabled bool   `json:"enabled"`
}

func NormalizeSignalNumber(raw string) string {
	n := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(raw))
	if !strings.HasPrefix(n, "+") && n != "" {
		n = "+" + n
	}
	if !SignalNumberRE.MatchString(n) {
		return ""
	}
	return n
}

func MaskSignalNumber(number string) string {
	if len(number) <= 5 {
		return "••••"
	}
	return number[:min(4, len(number)-4)] + " •••• " + number[len(number)-4:]
}

func SenderViews(doc AllowedSendersDocument) []SenderView {
	out := make([]SenderView, 0, len(doc.Senders))
	for _, row := range doc.Senders {
		out = append(out, SenderView{ID: row.ID, Label: row.Label, Masked: MaskSignalNumber(row.Number), Enabled: row.Enabled})
	}
	return out
}

func SenderID() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func ParseAllowedSenders(data map[string][]byte) (AllowedSendersDocument, error) {
	doc := AllowedSendersDocument{Version: 1, Senders: []AllowedSender{}}
	if raw := data[AllowedSendersKey]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return doc, fmt.Errorf("decode structured allowlist: %w", err)
		}
		if doc.Version != 1 {
			return doc, fmt.Errorf("unsupported allowlist version %d", doc.Version)
		}
	}
	// Transparently import the legacy CSV on the first structured edit.
	existing := map[string]bool{}
	for _, row := range doc.Senders {
		existing[row.Number] = true
	}
	for _, raw := range regexp.MustCompile(`[,;\n]`).Split(string(data["allowed-numbers"]), -1) {
		number := NormalizeSignalNumber(raw)
		if number == "" || existing[number] {
			continue
		}
		id, err := SenderID()
		if err != nil {
			return doc, err
		}
		doc.Senders = append(doc.Senders, AllowedSender{ID: id, Label: "Imported sender", Number: number, Enabled: true})
		existing[number] = true
	}
	for _, row := range doc.Senders {
		if row.ID == "" || NormalizeSignalNumber(row.Number) == "" {
			return doc, fmt.Errorf("stored allowlist contains an invalid row")
		}
	}
	return doc, nil
}

func EncodeAllowedSenders(current map[string][]byte, doc AllowedSendersDocument) (map[string][]byte, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	next := make(map[string][]byte, len(current)+1)
	for key, value := range current {
		next[key] = value
	}
	next[AllowedSendersKey] = raw
	// One source of truth after the first structured write.
	next["allowed-numbers"] = []byte("")
	return next, nil
}
