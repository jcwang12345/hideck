package device

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/upstreamproxy"
	"github.com/yibaiba/hideck/pkg/logger"
	"golang.org/x/sync/singleflight"
)

var voiceProxyEgressCache sync.Map
var voiceProxyEgressCheck singleflight.Group

type voiceProxyEgress struct {
	addr      string
	revision  time.Time
	checkedAt time.Time
	country   string
}

func voiceProxyCountry(ctx context.Context, proxy db.UpstreamProxy) string {
	if value, ok := voiceProxyEgressCache.Load(proxy.ID); ok {
		egress := value.(voiceProxyEgress)
		maxAge := 10 * time.Minute
		if egress.country == "" {
			maxAge = time.Minute
		}
		if egress.addr == proxy.Addr && egress.revision.Equal(proxy.UpdatedAt) && time.Since(egress.checkedAt) < maxAge {
			return egress.country
		}
	}
	key := proxy.ID + " " + proxy.Addr + " " + proxy.UpdatedAt.String()
	flight := voiceProxyEgressCheck.DoChan(key, func() (any, error) {
		probeCtx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		result := upstreamproxy.ProbeSOCKS5Egress(probeCtx, upstreamproxy.ProbeConfig{
			ProxyAddr: proxy.Addr, Username: proxy.Username, Password: proxy.Password, Timeout: 2500 * time.Millisecond,
		})
		value := voiceProxyEgress{addr: proxy.Addr, revision: proxy.UpdatedAt, checkedAt: time.Now(), country: result.CountryCode}
		voiceProxyEgressCache.Store(proxy.ID, value)
		return value.country, nil
	})
	select {
	case <-ctx.Done():
		return ""
	case result := <-flight:
		return result.Val.(string)
	}
}

func rankVoiceProxyEgress(ctx context.Context, candidates []db.UpstreamProxy, country string, configuredHome int) (homeCount, topTierCount int) {
	if country == "" {
		return 0, 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	measured := make([]string, len(candidates))
	var wg sync.WaitGroup
	for i, candidate := range candidates {
		wg.Go(func() { measured[i] = voiceProxyCountry(ctx, candidate) })
	}
	wg.Wait()
	return rankVoiceProxyCountries(candidates, country, configuredHome, measured)
}

func rankVoiceProxyCountries(candidates []db.UpstreamProxy, country string, configuredHome int, measured []string) (homeCount, topTierCount int) {
	rank := make(map[string]int, len(candidates))
	for i, candidate := range candidates {
		switch {
		case measured[i] == country:
			homeCount++
			topTierCount++
		case measured[i] == "" && i < configuredHome:
			homeCount++
			rank[candidate.ID] = 1
		default:
			rank[candidate.ID] = 2
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return rank[candidates[i].ID] < rank[candidates[j].ID] })
	if topTierCount == 0 {
		topTierCount = homeCount
	}
	return homeCount, topTierCount
}

func resolveRequiredVoiceProxies(req voWiFiProxyResolveRequest) ([]runtimehost.ProxyConfig, error) {
	if directVoWiFiTestEnabled() {
		logger.Warn("临时直连测试：VoWiFi 使用运营商直连", "trace_id", req.TraceID, "device", req.DeviceID)
		return nil, nil
	}
	if db.DB == nil {
		return nil, errors.New("通话前置代理配置不可用")
	}
	proxies, err := db.ListUpstreamProxies()
	if err != nil {
		return nil, fmt.Errorf("读取通话前置代理: %w", err)
	}
	rules, err := db.ListUpstreamProxyCountryRules()
	if err != nil {
		return nil, fmt.Errorf("读取 SIM 国家代理规则: %w", err)
	}
	preferredID := ""
	if iccid := db.CanonicalICCID(req.ICCID); iccid != "" {
		policy, err := db.GetCardPolicy(iccid)
		if err != nil && !errors.Is(err, db.ErrCardPolicyNotFound) {
			return nil, fmt.Errorf("读取 SIM 代理设置: %w", err)
		}
		if err == nil {
			preferredID = db.NormalizeVoWiFiUpstreamProxyID(policy.VowifiUpstreamProxyID)
			if preferredID == db.VoWiFiUpstreamProxyDirect {
				preferredID = ""
			}
		}
	}
	country, _ := upstreamproxy.CountryCodeFromHomeMCC(req.HomeMCC)
	candidates, configuredHome := orderVoiceProxies(proxies, rules, country, preferredID)
	if len(candidates) == 0 {
		return nil, errors.New("没有可用的通话前置代理，已阻止直连")
	}
	homeCount, topTierCount := rankVoiceProxyEgress(req.Ctx, candidates, country, configuredHome)
	if topTierCount > 1 && candidates[0].ID != preferredID {
		// The public DNS probe only ranks same-country endpoints. A negative
		// probe leaves the endpoint available for an actual carrier IKE attempt.
		picked := pickCountryPoolProxy(req.Ctx, candidates[:topTierCount]).Proxy
		if picked != nil {
			for i := 1; i < topTierCount; i++ {
				if candidates[i].ID == picked.ID {
					copy(candidates[1:i+1], candidates[:i])
					candidates[0] = *picked
					break
				}
			}
		}
	}
	configs := make([]runtimehost.ProxyConfig, 0, len(candidates))
	for _, candidate := range candidates {
		configs = append(configs, *proxyConfigFromDB(&candidate))
	}
	logger.Info("通话代理候选已准备", "trace_id", req.TraceID, "device", req.DeviceID,
		"sim_country", country, "home_candidates", homeCount, "proxy_candidates", len(configs))
	return configs, nil
}

func orderVoiceProxies(proxies []db.UpstreamProxy, rules []db.UpstreamProxyCountryRule, country, preferredID string) ([]db.UpstreamProxy, int) {
	home, enabled := make(map[string]bool), make(map[string]bool)
	for _, rule := range rules {
		if rule.Enabled {
			enabled[rule.UpstreamProxyID] = true
			if country != "" && country == upstreamproxy.NormalizeCountryCode(rule.CountryCode) {
				home[rule.UpstreamProxyID] = true
			}
		}
	}
	var domestic, fallback []db.UpstreamProxy
	for _, proxy := range proxies {
		host, port, err := net.SplitHostPort(strings.TrimSpace(proxy.Addr))
		if !proxy.Enabled || proxy.ID == "" || err != nil || host == "" || port == "" {
			continue
		}
		preferred := proxy.ID == preferredID
		if home[proxy.ID] {
			domestic = addVoiceProxy(domestic, proxy, preferred)
		} else if preferred || enabled[proxy.ID] {
			fallback = addVoiceProxy(fallback, proxy, preferred)
		}
	}
	return append(domestic, fallback...), len(domestic)
}

func addVoiceProxy(group []db.UpstreamProxy, proxy db.UpstreamProxy, preferred bool) []db.UpstreamProxy {
	if preferred {
		return append([]db.UpstreamProxy{proxy}, group...)
	}
	return append(group, proxy)
}

func directVoWiFiTestEnabled() bool {
	return os.Getenv("SKY_CARD_DIRECT_VOWIFI_TEST") == "1"
}

func ResolveCloudSIMVoiceProxies(ctx context.Context, deviceID, terminalID, iccid, mcc, traceID string) ([]runtimehost.ProxyConfig, error) {
	for id := range strings.SplitSeq(os.Getenv("SKY_CARD_DIRECT_VOWIFI_TEST_TERMINALS"), ",") {
		if strings.TrimSpace(id) == terminalID {
			return nil, nil
		}
	}
	if directVoWiFiTestEnabled() {
		return nil, errors.New("cloud SIM direct testing requires an explicit terminal")
	}
	return resolveRequiredVoiceProxies(voWiFiProxyResolveRequest{
		Ctx: ctx, HomeMCC: mcc, TraceID: traceID, DeviceID: deviceID, ICCID: iccid,
	})
}

// VoiceUsesProxy checks whether the current software IMS registration is
// eligible for calls under the proxy policy or the explicit terminal test mode.
func (p *Pool) VoiceUsesProxy(deviceID string) bool {
	if p == nil || p.IsNativeVoLTE(deviceID) || p.IsModemVoice(deviceID) {
		return false
	}
	instance := p.voWiFiHost().Instance(deviceID)
	if instance == nil {
		return false
	}
	state := instance.State()
	return state.TunnelReady && state.IMSReady && (state.ProxyID != "" || directVoWiFiTestEnabled())
}
