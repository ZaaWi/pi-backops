package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

type Config struct {
	Internal, Ingress, Timezone              string
	DSN, RedisAddr, RedisUser, RedisPassword string
	Mutations, DataOpsMutations              bool
	DataOpsInternalURL, DataOpsOpsToken      string
}

func Env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func Timezone() string { return Env("DEFAULT_TIMEZONE", Env("TZ", "Africa/Tripoli")) }
func Load(worker bool) (Config, error) {
	c := Config{Internal: Env("LISTEN_INTERNAL_ADDR", ":8080"), Ingress: Env("LISTEN_INGRESS_ADDR", ":8081"), Timezone: Timezone(), RedisAddr: os.Getenv("REDIS_ADDR"), RedisUser: os.Getenv("REDIS_USERNAME"), RedisPassword: os.Getenv("REDIS_PASSWORD")}
	required := []string{"PG_HOST", "PG_USER", "PG_DB", "PG_PASSWORD"}
	if !worker {
		required = append(required, "REDIS_ADDR", "REDIS_USERNAME", "REDIS_PASSWORD", "WATCHDOG_NAMESPACES", "AI_CONTROL_TOKEN", "INTEGRATIONS_NAMESPACE", "DATABASE_NAMESPACE")
	}
	for _, key := range required {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			return Config{}, fmt.Errorf("missing %s", key)
		}
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return Config{}, fmt.Errorf("invalid timezone")
	}
	port := Env("PG_PORT", "5432")
	if n, e := strconv.ParseUint(port, 10, 16); e != nil || n == 0 {
		return Config{}, fmt.Errorf("invalid PG_PORT")
	}
	u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(os.Getenv("PG_HOST"), port), User: url.UserPassword(os.Getenv("PG_USER"), os.Getenv("PG_PASSWORD")), Path: "/" + os.Getenv("PG_DB"), RawQuery: "sslmode=disable"}
	c.DSN = u.String()
	if worker {
		return c, nil
	}
	for _, addr := range []string{c.Internal, c.Ingress, c.RedisAddr} {
		_, p, e := net.SplitHostPort(addr)
		n, err := strconv.ParseUint(p, 10, 16)
		if e != nil || err != nil || n == 0 {
			return Config{}, fmt.Errorf("invalid service address")
		}
	}
	if c.Internal == c.Ingress {
		return Config{}, fmt.Errorf("listeners must differ")
	}
	for _, k := range []string{"PROMETHEUS_URL", "IOT_API_URL", "SIGNAL_API_URL", "AI_CONTROL_URL", "OLLAMA_URL", "INTEGRATIONS_URL", "DIMORA_OPS_URL"} {
		u, err := url.Parse(os.Getenv(k))
		if err != nil || u.User != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" || u.RawQuery != "" || u.Fragment != "" {
			return Config{}, fmt.Errorf("invalid %s", k)
		}
	}
	c.DataOpsInternalURL = os.Getenv("DATAOPS_INTERNAL_URL")
	c.DataOpsOpsToken = os.Getenv("DATAOPS_OPS_TOKEN")
	mutations := os.Getenv("LABOPS_MUTATIONS")
	c.DataOpsMutations = mutations == "1"
	switch strings.ToLower(strings.TrimSpace(mutations)) {
	case "1", "true":
		c.Mutations = true
	case "", "0", "false":
	default:
		return Config{}, fmt.Errorf("invalid LABOPS_MUTATIONS")
	}
	return c, nil
}
