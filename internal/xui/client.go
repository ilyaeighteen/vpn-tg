package xui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	BaseURL                 string
	APIToken                string
	InboundID               int
	HTTPTimeout             time.Duration
	SubscriptionURLTemplate string
	DefaultClient           ClientDefaults
}

type ClientDefaults struct {
	Flow       string
	LimitIP    int
	TotalGB    int64
	ExpireDays int
	Enable     bool
}

type Client struct {
	cfg  Config
	http *http.Client
}

type AddClientResult struct {
	Email string
	UUID  string
}

type ClientLinksResult struct {
	Email           string
	SubscriptionURL string
	Links           []string
}

type PanelClient struct {
	Email string
	ID    string
	SubID string
}

type apiResponse struct {
	Success bool            `json:"success"`
	Msg     string          `json:"msg"`
	Obj     json.RawMessage `json:"obj"`
}

type inbound struct {
	ID       int             `json:"id"`
	Settings json.RawMessage `json:"settings"`
}

type inboundSettings struct {
	Clients []inboundClient `json:"clients"`
}

type inboundClient struct {
	ID         string `json:"id"`
	Flow       string `json:"flow"`
	Email      string `json:"email"`
	LimitIP    int    `json:"limitIp"`
	TotalGB    int64  `json:"totalGB"`
	ExpiryTime int64  `json:"expiryTime"`
	Enable     bool   `json:"enable"`
	TgID       any    `json:"tgId"`
	SubID      string `json:"subId"`
	Reset      int    `json:"reset"`
}

// modernClient uses a numeric database ID, distinct from the protocol UUID.
type modernClient struct {
	ID         int64  `json:"id"`
	UUID       string `json:"uuid"`
	Email      string `json:"email"`
	SubID      string `json:"subId"`
	InboundIDs []int  `json:"inboundIds"`
}

type httpError struct {
	StatusCode int
	Path       string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("3x-ui returned HTTP %d from %s", e.StatusCode, e.Path)
}

func endpointUnavailable(err error) bool {
	var status *httpError
	return errors.As(err, &status) && (status.StatusCode == http.StatusNotFound || status.StatusCode == http.StatusMethodNotAllowed)
}

func NewClient(cfg Config) *Client {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	timeout := cfg.HTTPTimeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}

	return &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *Client) AddClient(ctx context.Context, inboundID int, email string) (AddClientResult, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return AddClientResult{}, errors.New("email is required")
	}
	if inboundID <= 0 {
		inboundID = c.cfg.InboundID
	}

	if inboundID <= 0 {
		return AddClientResult{}, errors.New("inbound id must be greater than 0")
	}
	// Detect the API with a read before attempting a write. Never retry a
	// failed mutation against another API: the first may already have applied.
	rows, modern, err := c.listModern(ctx)
	if err != nil {
		return AddClientResult{}, err
	}
	for _, row := range rows {
		if strings.EqualFold(row.Email, email) {
			return AddClientResult{}, fmt.Errorf("client already exists: %s", email)
		}
	}
	uuid, err := newUUID()
	if err != nil {
		return AddClientResult{}, err
	}

	client := inboundClient{
		ID:         uuid,
		Flow:       c.cfg.DefaultClient.Flow,
		Email:      email,
		LimitIP:    c.cfg.DefaultClient.LimitIP,
		TotalGB:    c.cfg.DefaultClient.TotalGB,
		ExpiryTime: expiryMillis(c.cfg.DefaultClient.ExpireDays),
		Enable:     c.cfg.DefaultClient.Enable,
		TgID:       "",
		SubID:      randomHex(8),
		Reset:      0,
	}

	if client.SubID == "" {
		return AddClientResult{}, errors.New("generate subscription id failed")
	}
	if modern {
		client.TgID = int64(0)
		resp, err := c.postJSON(ctx, "/panel/api/clients/add", struct {
			Client     inboundClient `json:"client"`
			InboundIDs []int         `json:"inboundIds"`
		}{client, []int{inboundID}})
		if err != nil {
			return AddClientResult{}, err
		}
		if err := mutationError(resp, "add client"); err != nil {
			return AddClientResult{}, err
		}
		return AddClientResult{Email: email, UUID: uuid}, nil
	}
	settings, err := json.Marshal(map[string][]inboundClient{"clients": []inboundClient{client}})
	if err != nil {
		return AddClientResult{}, err
	}

	form := url.Values{}
	form.Set("id", strconv.Itoa(inboundID))
	form.Set("settings", string(settings))

	resp, err := c.postForm(ctx, "/panel/api/inbounds/addClient", form)
	if err != nil {
		return AddClientResult{}, err
	}
	if !resp.Success {
		return AddClientResult{}, fmt.Errorf("3x-ui add client failed: %s", resp.Msg)
	}

	return AddClientResult{Email: email, UUID: uuid}, nil
}

func (c *Client) ListClients(ctx context.Context, inboundID int) ([]PanelClient, error) {
	if inboundID <= 0 {
		inboundID = c.cfg.InboundID
	}

	if inboundID <= 0 {
		return nil, errors.New("inbound id must be greater than 0")
	}
	rows, modern, err := c.listModern(ctx)
	if err != nil {
		return nil, err
	}
	if modern {
		clients := make([]PanelClient, 0, len(rows))
		for _, row := range rows {
			if containsInbound(row.InboundIDs, inboundID) {
				clients = append(clients, PanelClient{Email: row.Email, ID: strconv.FormatInt(row.ID, 10), SubID: row.SubID})
			}
		}
		return clients, nil
	}
	return c.listLegacy(ctx, inboundID)
}

func containsInbound(ids []int, id int) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func (c *Client) listModern(ctx context.Context) ([]modernClient, bool, error) {
	resp, err := c.get(ctx, "/panel/api/clients/list")
	if endpointUnavailable(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !resp.Success {
		return nil, true, fmt.Errorf("3x-ui list clients failed: %s", resp.Msg)
	}
	var rows []modernClient
	if err := json.Unmarshal(resp.Obj, &rows); err != nil {
		return nil, true, fmt.Errorf("decode clients: %w", err)
	}
	return rows, true, nil
}

func (c *Client) listLegacy(ctx context.Context, inboundID int) ([]PanelClient, error) {
	resp, err := c.get(ctx, "/panel/api/inbounds/get/"+strconv.Itoa(inboundID))
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, fmt.Errorf("3x-ui get inbound failed: %s", resp.Msg)
	}

	var item inbound
	if err := json.Unmarshal(resp.Obj, &item); err != nil {
		return nil, fmt.Errorf("decode inbound: %w", err)
	}

	var settings inboundSettings
	raw := bytes.TrimSpace(item.Settings)
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if raw[0] == '"' {
			var encoded string
			if err := json.Unmarshal(raw, &encoded); err != nil {
				return nil, fmt.Errorf("decode inbound settings: %w", err)
			}
			raw = []byte(encoded)
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return []PanelClient{}, nil
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return nil, fmt.Errorf("decode inbound settings: %w", err)
		}
	}

	clients := make([]PanelClient, 0, len(settings.Clients))
	for _, client := range settings.Clients {
		clients = append(clients, PanelClient{
			Email: client.Email,
			ID:    client.ID,
			SubID: client.SubID,
		})
	}
	return clients, nil
}

func (c *Client) FindClientByID(ctx context.Context, inboundID int, clientID string) (PanelClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return PanelClient{}, errors.New("client id is required")
	}

	clients, err := c.ListClients(ctx, inboundID)
	if err != nil {
		return PanelClient{}, err
	}
	for _, client := range clients {
		if client.ID == clientID {
			return client, nil
		}
	}
	return PanelClient{}, fmt.Errorf("client not found: %s", clientID)
}

func (c *Client) DeleteClientByEmail(ctx context.Context, inboundID int, email string) error {
	email = strings.TrimSpace(email)
	if email == "" {
		return errors.New("email is required")
	}
	if inboundID <= 0 {
		inboundID = c.cfg.InboundID
	}

	if inboundID <= 0 {
		return errors.New("inbound id must be greater than 0")
	}
	rows, modern, err := c.listModern(ctx)
	if err != nil {
		return err
	}
	if modern {
		for _, row := range rows {
			if row.Email == email && containsInbound(row.InboundIDs, inboundID) {
				// Detach only the configured inbound. Global /clients/del would
				// also remove this client's other inbounds and external configs.
				resp, err := c.postJSON(ctx, "/panel/api/clients/"+url.PathEscape(email)+"/detach", map[string][]int{"inboundIds": {inboundID}})
				if err != nil {
					return err
				}
				return mutationError(resp, "detach client")
			}
		}
		return fmt.Errorf("client not found in inbound %d: %s", inboundID, email)
	}
	path := "/panel/api/inbounds/" + strconv.Itoa(inboundID) + "/delClientByEmail/" + url.PathEscape(email)
	resp, err := c.postForm(ctx, path, url.Values{})
	if err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("3x-ui delete client failed: %s", resp.Msg)
	}
	return nil
}

func (c *Client) GetClientLinks(ctx context.Context, inboundID int, email string) (ClientLinksResult, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return ClientLinksResult{}, errors.New("email is required")
	}
	if inboundID <= 0 {
		inboundID = c.cfg.InboundID
	}

	if inboundID <= 0 {
		return ClientLinksResult{}, errors.New("inbound id must be greater than 0")
	}
	rows, modern, err := c.listModern(ctx)
	if err != nil {
		return ClientLinksResult{}, err
	}
	var client PanelClient
	if modern {
		found := false
		for _, row := range rows {
			if row.Email == email && containsInbound(row.InboundIDs, inboundID) {
				client = PanelClient{Email: row.Email, SubID: row.SubID}
				found = true
				break
			}
		}
		if !found {
			return ClientLinksResult{}, fmt.Errorf("client not found in inbound %d: %s", inboundID, email)
		}
	} else {
		client, err = c.findClientByEmail(ctx, inboundID, email)
		if err != nil {
			return ClientLinksResult{}, err
		}
	}
	path := "/panel/api/inbounds/getClientLinks/" + strconv.Itoa(inboundID) + "/" + url.PathEscape(email)
	if modern {
		path = "/panel/api/clients/links/" + url.PathEscape(email)
	}
	resp, err := c.get(ctx, path)
	if err != nil {
		return ClientLinksResult{}, err
	}
	if !resp.Success {
		return ClientLinksResult{}, fmt.Errorf("3x-ui get client links failed: %s", resp.Msg)
	}

	var links []string
	if err := json.Unmarshal(resp.Obj, &links); err != nil {
		return ClientLinksResult{}, fmt.Errorf("decode client links: %w", err)
	}

	subscriptionURL := c.subscriptionURL(client.SubID)

	return ClientLinksResult{Email: email, SubscriptionURL: subscriptionURL, Links: links}, nil
}

func (c *Client) findClientByEmail(ctx context.Context, inboundID int, email string) (PanelClient, error) {
	clients, err := c.ListClients(ctx, inboundID)
	if err != nil {
		return PanelClient{}, err
	}
	for _, client := range clients {
		if client.Email == email {
			return client, nil
		}
	}
	return PanelClient{}, fmt.Errorf("client not found: %s", email)
}

func (c *Client) subscriptionURL(subID string) string {
	subID = strings.TrimSpace(subID)
	template := strings.TrimSpace(c.cfg.SubscriptionURLTemplate)
	if subID == "" || template == "" {
		return ""
	}

	escapedSubID := url.PathEscape(subID)
	if strings.Contains(template, ":subid") {
		return strings.ReplaceAll(template, ":subid", escapedSubID)
	}
	return strings.TrimRight(template, "/") + "/" + escapedSubID
}

// A saved change can still be waiting for a remote node. Surface that state
// instead of telling Telegram that access has already changed everywhere.
func mutationError(resp apiResponse, operation string) error {
	if !resp.Success {
		return fmt.Errorf("3x-ui %s failed: %s", operation, resp.Msg)
	}
	var state struct {
		NodePending bool `json:"nodePending"`
	}
	if len(resp.Obj) > 0 {
		if err := json.Unmarshal(resp.Obj, &state); err != nil {
			return fmt.Errorf("decode %s result: %w", operation, err)
		}
	}
	if state.NodePending {
		return fmt.Errorf("3x-ui %s saved, but node synchronization is pending; check the panel before retrying", operation)
	}
	return nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any) (apiResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return apiResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return apiResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)
	return c.do(req, path)
}

func (c *Client) get(ctx context.Context, path string) (apiResponse, error) {
	endpoint := c.cfg.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return apiResponse{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)

	return c.do(req, path)
}

func (c *Client) postForm(ctx context.Context, path string, form url.Values) (apiResponse, error) {
	endpoint := c.cfg.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return apiResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)

	return c.do(req, path)
}

func (c *Client) do(req *http.Request, path string) (apiResponse, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return apiResponse{}, err
	}
	defer res.Body.Close()

	const maxResponseBytes = 16 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return apiResponse{}, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return apiResponse{}, &httpError{StatusCode: res.StatusCode, Path: path}
	}

	if len(body) > maxResponseBytes {
		return apiResponse{}, errors.New("3x-ui response exceeds 16 MiB")
	}
	contentType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if contentType != "" && contentType != "application/json" && !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return apiResponse{}, fmt.Errorf("3x-ui returned non-json response from %s", path)
	}

	var parsed apiResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return apiResponse{}, fmt.Errorf("decode 3x-ui response: %w", err)
	}
	return parsed, nil
}

func expiryMillis(days int) int64 {
	if days <= 0 {
		return 0
	}
	return time.Now().AddDate(0, 0, days).UnixMilli()
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func randomHex(bytesCount int) string {
	data := make([]byte, bytesCount)
	if _, err := rand.Read(data); err != nil {
		return ""
	}
	return hex.EncodeToString(data)
}
