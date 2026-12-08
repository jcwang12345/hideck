package device

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/db"
)

func TestVoiceProxyCountryOrder(t *testing.T) {
	proxy := func(id string, enabled bool) db.UpstreamProxy {
		return db.UpstreamProxy{ID: id, Addr: "127.0.0.1:1080", Enabled: enabled}
	}
	rule := func(country, id string) db.UpstreamProxyCountryRule {
		return db.UpstreamProxyCountryRule{CountryCode: country, UpstreamProxyID: id, Enabled: true}
	}
	proxies := []db.UpstreamProxy{proxy("foreign", true), proxy("home-a", true), proxy("home-b", true),
		proxy("disabled", false), proxy("unassigned", true)}
	rules := []db.UpstreamProxyCountryRule{rule("US", "foreign"), rule("MY", "home-a"), rule("MY", "home-b"), rule("MY", "disabled")}
	chosen, domestic := orderVoiceProxies(proxies, rules, "MY", "foreign")
	require.Equal(t, 2, domestic)
	require.Equal(t, []db.UpstreamProxy{proxies[1], proxies[2], proxies[0]}, chosen)
	chosen, domestic = orderVoiceProxies(proxies, rules, "MY", "home-b")
	require.Equal(t, 2, domestic)
	require.Equal(t, []db.UpstreamProxy{proxies[2], proxies[1], proxies[0]}, chosen)
}

func TestVoiceProxyPolicyNeverFallsBackToDirect(t *testing.T) {
	openDeviceTestDB(t)
	loadDeviceCountryTableFixture(t)
	iccid := "8944109999999999999"
	require.NoError(t, db.UpsertCardPolicy(db.CardPolicy{
		ICCID: iccid, VowifiUpstreamProxyID: db.VoWiFiUpstreamProxyDirect, Source: "user",
	}))
	chosen, err := resolveRequiredVoiceProxies(voWiFiProxyResolveRequest{HomeMCC: "310", ICCID: iccid})
	require.ErrorContains(t, err, "前置代理")
	require.Empty(t, chosen)
	require.NoError(t, db.UpsertUpstreamProxy(db.UpstreamProxy{ID: "us", Addr: "127.0.0.1:1080", Enabled: true}))
	require.NoError(t, db.UpsertUpstreamProxyCountryRule(db.UpstreamProxyCountryRule{CountryCode: "US", UpstreamProxyID: "us", Enabled: true}))
	chosen, err = resolveRequiredVoiceProxies(voWiFiProxyResolveRequest{ICCID: iccid})
	require.NoError(t, err)
	require.Len(t, chosen, 1)
	require.Equal(t, "us", chosen[0].ID)
}

func TestVoiceProxyMeasuredEgressOverridesMislabelledCountry(t *testing.T) {
	configured := []db.UpstreamProxy{{ID: "labelled-home"}, {ID: "unverified-home"}, {ID: "actual-home"}}
	home, top := rankVoiceProxyCountries(configured, "MY", 2, []string{"US", "", "MY"})
	require.Equal(t, 2, home)
	require.Equal(t, 1, top)
	require.Equal(t, []db.UpstreamProxy{{ID: "actual-home"}, {ID: "unverified-home"}, {ID: "labelled-home"}}, configured)
}
