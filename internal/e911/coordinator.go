package e911

import (
	"context"
	"errors"
	"strings"

	"github.com/iniwex5/vowifi-go/runtimehost/carrier"
	runtimee911 "github.com/iniwex5/vowifi-go/runtimehost/e911"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/modem"
	"github.com/yibaiba/hideck/internal/websheet"
)

// ErrNotSupported means device status does not support e911 updates.
var ErrNotSupported = errors.New("e911 update not supported by current status")

var ErrProviderUnavailable = errors.New("e911 entitlement provider unavailable or unsupported")
var ErrChallengeIncomplete = errors.New("e911 websheet requires cellular authentication")
var ErrCarrierWebsheetAbsent = errors.New("e911 websheet url not provided by carrier")
var ErrIdentityUnavailable = errors.New("identity information unavailable")

const WebsheetMetadataICCID = "e911_iccid"

type Coordinator struct {
	DeviceID    string
	OwnerUserID string
	Pool        *device.Pool
	Websheets   *websheet.Broker
}

func NewCoordinator(deviceID string, pool *device.Pool, websheets *websheet.Broker) *Coordinator {
	return &Coordinator{
		DeviceID:  deviceID,
		Pool:      pool,
		Websheets: websheets,
	}
}

func (c *Coordinator) StartWebsheet(ctx context.Context, deviceID string) (websheet.Info, error) {
	if c == nil || c.Pool == nil || c.Websheets == nil {
		return websheet.Info{}, ErrProviderUnavailable
	}

	w := c.Pool.GetWorker(deviceID)
	if w == nil {
		return websheet.Info{}, ErrIdentityUnavailable
	}

	status := w.ProjectDeviceStatus()
	if !SetupAvailable(status) {
		return websheet.Info{}, ErrNotSupported
	}

	mcc, mnc := nativePLMN(status)
	cfg := carrier.ResolveEffectiveCarrierConfig(mcc, mnc)
	if !cfg.E911.Enabled || strings.TrimSpace(cfg.E911.Provider) == "" {
		return websheet.Info{}, ErrProviderUnavailable
	}

	akaProvider := device.BuildAKAProvider(w, deviceID)
	identity := buildRuntimeE911Identity(status, mcc, mnc, displayName(w))
	if strings.TrimSpace(identity.IMSI) == "" || strings.TrimSpace(identity.IMEI) == "" ||
		strings.TrimSpace(identity.MCC) == "" || strings.TrimSpace(identity.MNC) == "" {
		return websheet.Info{}, ErrIdentityUnavailable
	}

	var req websheet.Request
	trace := &startTrace{
		entitlementTraceSink: entitlementTraceSink{deviceID: deviceID},
		failure:              StartFailure{Stage: StageRoute},
	}
	proxy, err := c.Pool.ResolveVoWiFiEntitlementProxy(ctx, deviceID, status.ICCID, mcc)
	if err != nil {
		return websheet.Info{}, trace.fail(err)
	}
	entitlementHTTPClient, err := entitlementClientForProxy(proxy)
	if err != nil {
		return websheet.Info{}, trace.fail(err)
	}
	websheetTransport, err := websheetTransportForProxy(proxy)
	if err != nil {
		return websheet.Info{}, trace.fail(err)
	}

	entitlementClient := httpClientAdapter{
		deviceID: deviceID,
		client:   entitlementHTTPClient,
	}

	if akaProvider != nil {
		akaProvider = tracedAKAProvider{provider: akaProvider, trace: trace}
	}
	trace.failure.Stage = StageCarrierRequest
	websheetReq, err := runtimee911.StartEmergencyAddressUpdateCurrent(ctx, runtimee911.Request{
		Carrier:     cfg,
		Identity:    identity,
		AKAProvider: akaProvider,
		Client:      entitlementClient,
		Trace:       trace,
		URL:         cfg.E911.EntitlementEndpoint,
	})
	if err != nil {
		switch {
		case errors.Is(err, runtimee911.ErrUnsupportedProvider):
			err = ErrProviderUnavailable
		case errors.Is(err, runtimee911.ErrChallengeNotImplemented):
			err = ErrChallengeIncomplete
		case errors.Is(err, runtimee911.ErrWebsheetUnavailable):
			err = ErrCarrierWebsheetAbsent
		}
		return websheet.Info{}, trace.fail(err)
	}

	req.URL = websheetReq.URL
	req.UserData = websheetReq.UserData
	req.ContentType = websheetReq.ContentType
	req.Title = websheetReq.Title
	req.Transport = websheetTransport
	req.HeaderProfile = websheetReq.WebsheetProfile
	req.Metadata = map[string]string{WebsheetMetadataICCID: status.ICCID}
	for _, seed := range websheetReq.CookieSeeds {
		req.CookieSeeds = append(req.CookieSeeds, websheet.CookieSeed{
			SourceURL: seed.SourceURL,
			SetCookie: seed.SetCookie,
		})
	}

	info, err := c.createOwnedWebsheet(ctx, req)
	if err != nil {
		trace.failure.Stage = StageWebsheet
		return websheet.Info{}, trace.fail(err)
	}
	return info, nil
}

func (c *Coordinator) createOwnedWebsheet(ctx context.Context, req websheet.Request) (websheet.Info, error) {
	if c == nil || c.Websheets == nil {
		return websheet.Info{}, ErrProviderUnavailable
	}
	req.OwnerUserID = c.OwnerUserID
	session, err := c.Websheets.Create(ctx, req)
	if err != nil {
		return websheet.Info{}, err
	}
	return session.Info(), nil
}

func displayName(w *device.Worker) string {
	if w == nil {
		return "HiDeck"
	}
	cfg := w.Config
	if cfg.Name != "" {
		return cfg.Name
	}
	return "HiDeck " + w.ID
}

func buildATTSIPUsername(imsi string) string {
	if imsi == "" {
		return ""
	}
	return imsi + "@private.att.net"
}

func buildRuntimeE911Identity(status modem.DeviceStatus, mcc, mnc, name string) runtimee911.Identity {
	return runtimee911.Identity{
		IMSI:        status.IMSI,
		ICCID:       status.ICCID,
		IMEI:        status.IMEI,
		MCC:         mcc,
		MNC:         mnc,
		GID1:        status.GID1,
		SIPUsername: buildATTSIPUsername(status.IMSI),
		DisplayName: name,
	}
}

type httpClientAdapter struct {
	deviceID string
	client   runtimee911.HTTPClient
}

func (a httpClientAdapter) Do(req *runtimee911.HTTPRequest) (*runtimee911.HTTPResponse, error) {
	if req == nil {
		return nil, errors.New("e911 entitlement HTTP request is nil")
	}
	headers := make([]runtimee911.HeaderPair, len(req.Headers))
	for i, h := range req.Headers {
		headers[i] = runtimee911.HeaderPair{Key: h.Key, Value: h.Value}
	}

	client := a.client
	if client == nil {
		client = runtimee911.NewDefaultHTTPClient()
	}
	resp, err := client.Do(&runtimee911.HTTPRequest{
		Context: req.Context,
		Method:  req.Method,
		URL:     req.URL,
		Headers: headers,
		Body:    append([]byte(nil), req.Body...),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("e911 entitlement HTTP client returned nil response")
	}

	body := append([]byte(nil), resp.Body...)
	return &runtimee911.HTTPResponse{
		StatusCode: resp.StatusCode,
		Headers:    append([]runtimee911.HeaderPair(nil), resp.Headers...),
		Body:       body,
	}, nil
}
