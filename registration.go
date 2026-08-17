package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
)

type registrationPayload struct {
	AppID       string `json:"app_id"`
	Hostname    string `json:"hostname"`
	IP          string `json:"ip"`
	Port        int    `json:"port"`
	MetricsPath string `json:"metrics_path"`
	MetricsURL  string `json:"metrics_url"`
	ReportedAt  string `json:"reported_at"`
}

func startPrometheusRegistration(registerURL string, logger log.Logger) {
	if registerURL == "" {
		return
	}
	client := &http.Client{Timeout: 10 * time.Second}
	go runPrometheusRegistration(context.Background(), registerURL, time.Minute, 10, client, logger)
}

func runPrometheusRegistration(ctx context.Context, registerURL string, interval time.Duration, retries int, client *http.Client, logger log.Logger) {
	for attempt := 0; attempt <= retries; attempt++ {
		err := postPrometheusRegistration(ctx, registerURL, client)
		if err == nil {
			level.Info(logger).Log("msg", "registered node_exporter with central Prometheus service", "url", registerURL, "attempt", attempt+1)
			return
		}
		level.Warn(logger).Log("msg", "central Prometheus registration failed", "url", registerURL, "attempt", attempt+1, "err", err)
		if attempt == retries {
			break
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	level.Error(logger).Log("msg", "central Prometheus registration stopped after retry window", "url", registerURL)
}

func postPrometheusRegistration(ctx context.Context, registerURL string, client *http.Client) error {
	ip := registrationIP(registerURL)
	hostname, _ := os.Hostname()
	payload := registrationPayload{AppID: "com.ugreen.node_exporter", Hostname: hostname, IP: ip, Port: 9100, MetricsPath: "/metrics", MetricsURL: "http://" + net.JoinHostPort(ip, "9100") + "/metrics", ReportedAt: time.Now().UTC().Format(time.RFC3339)}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, registerURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "node_exporter-upk/1.0")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("registration service returned %s", response.Status)
	}
	return nil
}

func registrationIP(registerURL string) string {
	u, err := url.Parse(registerURL)
	if err == nil && u.Hostname() != "" {
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		if connection, dialErr := net.DialTimeout("udp", net.JoinHostPort(u.Hostname(), port), 2*time.Second); dialErr == nil {
			defer connection.Close()
			if address, ok := connection.LocalAddr().(*net.UDPAddr); ok && address.IP != nil {
				return address.IP.String()
			}
		}
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip != nil && ip.To4() != nil {
				return ip.String()
			}
		}
	}
	return "127.0.0.1"
}
