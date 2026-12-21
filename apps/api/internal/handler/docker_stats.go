package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/response"
)

type ContainerStat struct {
	Service       string  `json:"service"`
	Name          string  `json:"name"`
	State         string  `json:"state"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryUsedMB  float64 `json:"memory_used_mb"`
	MemoryLimitMB float64 `json:"memory_limit_mb"`
}

type dockerContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

type dockerStatsPayload struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

var (
	dockerStatsCacheMu  sync.Mutex
	dockerStatsCache    []ContainerStat
	dockerStatsCachedAt time.Time
	// Serializes collection so concurrent dashboard polls share one
	// round of stats requests instead of stampeding the socket proxy.
	dockerStatsCollectMu sync.Mutex

	dockerClientMu      sync.Mutex
	dockerClientHost    string
	dockerClientCached  *http.Client
	dockerClientBaseURL string
)

const dockerStatsCacheTTL = 2 * time.Second

var serviceDisplayOrder = map[string]int{
	"web":                 1,
	"api":                 2,
	"parser":              3,
	"recorder":            4,
	"media-worker":        5,
	"scheduler":           6,
	"postgres":            7,
	"redis":               8,
	"docker-socket-proxy": 9,
}

// dockerAPIClient resolves and caches a reusable HTTP client for the Docker API.
//
// In compose deployments DOCKER_HOST points at the read-only
// docker-socket-proxy (tcp://docker-socket-proxy:2375), so the api
// container never mounts the raw docker.sock. Without DOCKER_HOST it
// falls back to the local unix socket for host-side development.
// ok=false means stats are unavailable and the dashboard shows none.
func dockerAPIClient(timeout time.Duration) (client *http.Client, baseURL string, ok bool) {
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}

	dockerClientMu.Lock()
	defer dockerClientMu.Unlock()
	if dockerClientCached != nil && dockerClientHost == host {
		return dockerClientCached, dockerClientBaseURL, true
	}

	var (
		c   *http.Client
		url string
	)
	switch {
	case strings.HasPrefix(host, "tcp://"):
		addr := strings.TrimSuffix(strings.TrimPrefix(host, "tcp://"), "/")
		if addr == "" {
			return nil, "", false
		}
		c = &http.Client{
			Timeout: timeout,
			// Proxy: nil — never route the internal socket-proxy
			// through an outbound HTTP_PROXY from the environment.
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     60 * time.Second,
			},
		}
		url = "http://" + addr
	case strings.HasPrefix(host, "http://"), strings.HasPrefix(host, "https://"):
		c = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     60 * time.Second,
			},
		}
		url = strings.TrimSuffix(host, "/")
	case strings.HasPrefix(host, "unix://"):
		socketPath := strings.TrimPrefix(host, "unix://")
		if socketPath == "" {
			return nil, "", false
		}
		if _, err := os.Stat(socketPath); err != nil {
			return nil, "", false
		}
		dialer := &net.Dialer{Timeout: 2 * time.Second}
		c = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     60 * time.Second,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dialer.DialContext(ctx, "unix", socketPath)
				},
			},
		}
		url = "http://docker"
	default:
		return nil, "", false
	}

	dockerClientHost = host
	dockerClientCached = c
	dockerClientBaseURL = url
	return c, url, true
}

func collectContainerStats() []ContainerStat {
	client, baseURL, ok := dockerAPIClient(10 * time.Second)
	if !ok {
		return nil
	}

	dockerStatsCollectMu.Lock()
	defer dockerStatsCollectMu.Unlock()

	dockerStatsCacheMu.Lock()
	if time.Since(dockerStatsCachedAt) < dockerStatsCacheTTL && dockerStatsCache != nil {
		cached := make([]ContainerStat, len(dockerStatsCache))
		copy(cached, dockerStatsCache)
		dockerStatsCacheMu.Unlock()
		return cached
	}
	dockerStatsCacheMu.Unlock()

	// Detached from the HTTP request: the dashboard aborts its previous
	// poll whenever a task event arrives, and tying collection to that
	// context killed in-flight stats requests, leaving 0.0 values that
	// then got cached. One stats call takes ~2s (daemon sampling).
	reqCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filters := url.QueryEscape(`{"label":["com.docker.compose.project=aclex"]}`)
	listURL := fmt.Sprintf("%s/containers/json?all=1&filters=%s", baseURL, filters)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, listURL, nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var containers []dockerContainerSummary
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		return nil
	}

	results := make([]ContainerStat, len(containers))
	var wg sync.WaitGroup
	var successMu sync.Mutex
	successes := 0
	for i, c := range containers {
		service := c.Labels["com.docker.compose.service"]
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if service == "" {
			service = name
		}
		results[i] = ContainerStat{
			Service: service,
			Name:    name,
			State:   c.State,
		}
		if c.State != "running" {
			continue
		}
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			statsURL := fmt.Sprintf("%s/containers/%s/stats?stream=false", baseURL, id)
			sReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, statsURL, nil)
			if err != nil {
				return
			}
			sResp, err := client.Do(sReq)
			if err != nil {
				return
			}
			defer sResp.Body.Close()
			if sResp.StatusCode != http.StatusOK {
				return
			}
			var payload dockerStatsPayload
			if err := json.NewDecoder(sResp.Body).Decode(&payload); err != nil {
				return
			}

			var cpuPercent float64
			if payload.CPUStats.CPUUsage.TotalUsage >= payload.PreCPUStats.CPUUsage.TotalUsage &&
				payload.CPUStats.SystemCPUUsage > payload.PreCPUStats.SystemCPUUsage {
				cpuDelta := float64(payload.CPUStats.CPUUsage.TotalUsage - payload.PreCPUStats.CPUUsage.TotalUsage)
				sysDelta := float64(payload.CPUStats.SystemCPUUsage - payload.PreCPUStats.SystemCPUUsage)
				onlineCPUs := float64(payload.CPUStats.OnlineCPUs)
				if onlineCPUs == 0 {
					onlineCPUs = float64(len(payload.CPUStats.CPUUsage.PercpuUsage))
				}
				if onlineCPUs == 0 {
					onlineCPUs = 1
				}
				cpuPercent = (cpuDelta / sysDelta) * onlineCPUs * 100.0
			}

			memUsage := payload.MemoryStats.Usage
			cache := payload.MemoryStats.Stats["inactive_file"]
			if cache == 0 {
				cache = payload.MemoryStats.Stats["cache"]
			}
			if memUsage > cache {
				memUsage -= cache
			}

			results[idx].CPUPercent = cpuPercent
			results[idx].MemoryUsedMB = float64(memUsage) / (1024 * 1024)
			results[idx].MemoryLimitMB = float64(payload.MemoryStats.Limit) / (1024 * 1024)
			successMu.Lock()
			successes++
			successMu.Unlock()
		}(i, c.ID)
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		oi, okI := serviceDisplayOrder[results[i].Service]
		oj, okJ := serviceDisplayOrder[results[j].Service]
		if okI && okJ {
			return oi < oj
		}
		if okI {
			return true
		}
		if okJ {
			return false
		}
		return results[i].Service < results[j].Service
	})

	// Never cache a failed round: zeros would stick on the dashboard
	// until the cache expired. Keep serving the last good round.
	if successes == 0 {
		dockerStatsCacheMu.Lock()
		cached := dockerStatsCache
		dockerStatsCacheMu.Unlock()
		if cached != nil {
			return cached
		}
		return results
	}

	dockerStatsCacheMu.Lock()
	dockerStatsCache = results
	dockerStatsCachedAt = time.Now()
	dockerStatsCacheMu.Unlock()

	return results
}

// SystemContainers returns lightweight live container CPU/memory samples for
// real-time dashboard polling without re-running overview DB queries.
func (s *Server) SystemContainers(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to view container stats")
		return
	}
	stats := collectContainerStats()
	if stats == nil {
		stats = []ContainerStat{}
	}
	response.OK(w, map[string]any{
		"containers":     stats,
		"uptime_seconds": int64(time.Since(s.StartedAt).Seconds()),
		"sampled_at":     time.Now().UTC().Format(time.RFC3339),
	})
}
