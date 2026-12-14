package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"lmhcan/internal/canbus"
	"lmhcan/internal/managed"
	"lmhcan/internal/publish"
	"lmhcan/internal/serialport"
)

// The agent puts the LMH itself on MQTT under <prefix>/<cpu_id>/:
//
//	status            retained JSON {"v":1,"state":"online"|"offline",...}; "offline" is the last will
//	cmd               subscribed; "ping" or {"cmd":"ping","request_id":"..."}
//	cmd/resp          JSON reply to a cmd, echoing request_id
//	config            subscribed (retained, from the backend): the devices to run
//	config/ack        which devices started, and why the others did not
//	dev/<device>/state  readings of each running device (package managed)
//
// The status is published only after the broker has acknowledged the
// subscriptions, so "online" means the LMH can also be reached.

// statusVersion is the "v" field of the agent's JSON messages.
const statusVersion = 1

func cmdAgent(args []string) int {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	host := fs.String("host", os.Getenv("LMH_MQTT_HOST"), "MQTT broker host (env LMH_MQTT_HOST)")
	port := fs.Int("port", envInt("LMH_MQTT_PORT", 1883), "MQTT broker port (env LMH_MQTT_PORT)")
	user := fs.String("user", os.Getenv("LMH_MQTT_USER"), "MQTT username (env LMH_MQTT_USER)")
	prefix := fs.String("prefix", envOr("LMH_TOPIC_PREFIX", "lmh"), "topic prefix (env LMH_TOPIC_PREFIX)")
	id := fs.String("id", os.Getenv("LMH_ID"), "LMH id (env LMH_ID); default: the CPU serial from /proc/cpuinfo")
	heartbeat := fs.Int("heartbeat", envInt("LMH_HEARTBEAT_S", 30), "seconds between status re-publishes (env LMH_HEARTBEAT_S)")
	listenOnly := fs.String("can-listen-only", envOr("LMH_CAN_LISTEN_ONLY", "on"), "CAN interfaces in listen-only mode: on|off (env LMH_CAN_LISTEN_ONLY); off is needed when the LMH is the only other device on the battery's CAN bus")
	ports := fs.String("ports", os.Getenv("LMH_PORTS"), "port labels for devices from the backend, e.g. RS485-3=/dev/ttyACM1,CAN-1=can1 (env LMH_PORTS); USB adapter paths need no entry")
	fs.Parse(args)
	// The password is taken from the environment only, so it never shows in ps.
	pass := os.Getenv("LMH_MQTT_PASS")
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if *host == "" {
		log.Error("no broker: set -host or LMH_MQTT_HOST")
		return 2
	}
	if *heartbeat < 1 {
		log.Error("-heartbeat must be at least 1 s")
		return 2
	}
	if *id == "" {
		s, err := cpuSerial("/proc/cpuinfo")
		if err != nil {
			log.Error("no LMH id", "err", err, "hint", "pass -id or LMH_ID on a machine without a CPU serial")
			return 1
		}
		*id = s
	}
	if *listenOnly != "on" && *listenOnly != "off" {
		log.Error("-can-listen-only / LMH_CAN_LISTEN_ONLY must be on or off")
		return 2
	}
	portMap, err := managed.ParsePorts(*ports)
	if err != nil {
		log.Error("bad -ports / LMH_PORTS", "err", err)
		return 2
	}
	base := strings.Trim(*prefix, "/") + "/" + *id
	statusTopic, cmdTopic, configTopic := base+"/status", base+"/cmd", base+"/config"
	hostname, _ := os.Hostname()
	started := time.Now()

	online := func() []byte {
		b, _ := json.Marshal(map[string]any{
			"v": statusVersion, "state": "online", "id": *id, "ts": time.Now().Unix(),
			"version": version, "hostname": hostname, "uptime_s": int64(time.Since(started).Seconds()),
		})
		return b
	}
	offline, _ := json.Marshal(map[string]any{"v": statusVersion, "state": "offline", "id": *id})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var client *publish.MQTT
	mgr := &managed.Manager{Base: base, Ports: portMap, Log: log,
		CANListenOnly: *listenOnly == "on",
		OpenSerial:    serialport.Open, OpenCAN: func(i string) (canbus.Bus, error) { return canbus.OpenSocketCAN(i) },
		SetupCAN: canbus.SetupInterface}
	configs := make(chan managed.Config, 1)
	client = publish.NewMQTT(publish.MQTTConfig{
		Host: *host, Port: *port, ClientID: "lmh-agent-" + *id,
		Username: *user, Password: pass,
		WillTopic: statusTopic, WillPayload: string(offline),
		Subscribe: []string{cmdTopic, configTopic},
		OnConnect: func(m *publish.MQTT) {
			log.Info("subscribed, publishing online status", "topic", statusTopic)
			m.Publish(statusTopic, online(), true)
		},
		OnMessage: func(topic string, payload []byte) {
			if topic == configTopic {
				var cfg managed.Config
				if err := json.Unmarshal(payload, &cfg); err != nil || cfg.V == 0 {
					log.Warn("ignoring bad config", "err", err, "bytes", len(payload))
					return
				}
				select {
				case <-configs: // drop an older one still waiting
				default:
				}
				configs <- cfg
				return
			}
			if topic != cmdTopic {
				return
			}
			resp := agentCommand(payload)
			log.Info("command", "cmd", resp["cmd"], "ok", resp["ok"])
			b, _ := json.Marshal(resp)
			client.Publish(cmdTopic+"/resp", b, false)
		},
	}, log)

	mgr.Pub = client
	// Configs are applied one at a time, away from the MQTT reader; a newer
	// one waiting replaces an older one.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case cfg := <-configs:
				results, ok := mgr.Apply(ctx, cfg)
				if !ok {
					continue
				}
				if results == nil {
					results = []managed.Result{}
				}
				b, _ := json.Marshal(map[string]any{"v": statusVersion, "version": cfg.Version, "ok": true, "devices": results})
				if err := client.Publish(configTopic+"/ack", b, false); err != nil {
					log.Warn("config ack not sent", "err", err)
				}
			}
		}
	}()

	log.Info("agent starting", "id", *id, "broker", fmt.Sprintf("%s:%d", *host, *port), "subscribe", cmdTopic+", "+configTopic, "status", statusTopic, "ports", portMap, "can_listen_only", *listenOnly)
	t := time.NewTicker(time.Duration(*heartbeat) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			mgr.Stop()
			// A clean DISCONNECT makes the broker drop the last will, so say offline first.
			client.Publish(statusTopic, offline, true)
			client.Close()
			log.Info("agent stopped")
			return 0
		case <-t.C:
			client.Publish(statusTopic, online(), true) // fails quietly while disconnected; OnConnect re-sends
		}
	}
}

// agentCommand answers one message from the cmd topic: plain text ("ping") or
// JSON ({"cmd":"ping","request_id":"..."}).
func agentCommand(payload []byte) map[string]any {
	var req struct {
		Cmd       string `json:"cmd"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		req.Cmd = strings.TrimSpace(string(payload))
	}
	resp := map[string]any{"v": statusVersion, "cmd": req.Cmd, "ts": time.Now().Unix()}
	if req.RequestID != "" {
		resp["request_id"] = req.RequestID
	}
	switch req.Cmd {
	case "ping":
		resp["ok"] = true
	default:
		resp["ok"] = false
		resp["error"] = "unknown command"
	}
	return resp
}

// cpuSerial returns the "Serial" line of /proc/cpuinfo (Raspberry Pi CM4 / CM5).
func cpuSerial(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.TrimSpace(k) == "Serial" {
			if v = strings.TrimSpace(v); v != "" && strings.Trim(v, "0") != "" {
				return v, nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("no CPU serial in " + path)
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil {
		return n
	}
	return def
}
