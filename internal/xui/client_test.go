package xui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const prefix = "/architecture-page"
const modernRows = `[{"id":42,"uuid":"protocol-uuid","email":"alice+vpn@example.com","subId":"sub-42","inboundIds":[7,9]},{"id":43,"uuid":"other-uuid","email":"other","inboundIds":[9]}]`

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing bearer token")
		}
		if !strings.HasPrefix(r.URL.Path, prefix+"/panel/api/") {
			t.Errorf("lost custom base path: %s", r.URL.Path)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return NewClient(Config{BaseURL: server.URL + prefix + "/", APIToken: "test-token", InboundID: 7,
		SubscriptionURLTemplate: "https://sub.example/sub/:subid",
		DefaultClient:           ClientDefaults{Enable: true, Flow: "xtls-rprx-vision", LimitIP: 2, TotalGB: 12345, ExpireDays: 3}})
}

func respond(w http.ResponseWriter, obj string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"success":true,"obj":%s}`, obj)
}

func TestModernClientListAndButtons(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != prefix+"/panel/api/clients/list" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		respond(w, modernRows)
	})
	clients, err := c.ListClients(context.Background(), 0)
	want := []PanelClient{{Email: "alice+vpn@example.com", ID: "42", SubID: "sub-42"}}
	if err != nil || !reflect.DeepEqual(clients, want) {
		t.Fatalf("got %#v, %v", clients, err)
	}
	client, err := c.FindClientByID(context.Background(), 7, "42")
	if err != nil || client != want[0] {
		t.Fatalf("numeric button lookup: %#v, %v", client, err)
	}
	if _, err := c.FindClientByID(context.Background(), 7, "43"); err == nil {
		t.Fatal("found client belonging to another inbound")
	}
}

func TestCreateClientRequestFormats(t *testing.T) {
	for _, modern := range []bool{true, false} {
		t.Run(fmt.Sprint(modern), func(t *testing.T) {
			ids := make(chan string, 1)
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == prefix+"/panel/api/clients/list" {
					if modern {
						respond(w, `[]`)
					} else {
						w.WriteHeader(404)
					}
					return
				}
				if r.Method != "POST" {
					t.Errorf("expected POST, got %s", r.Method)
				}
				var client map[string]any
				if modern {
					if r.URL.Path != prefix+"/panel/api/clients/add" || r.Header.Get("Content-Type") != "application/json" {
						t.Errorf("wrong modern request: %s %s", r.URL.Path, r.Header.Get("Content-Type"))
					}
					var body struct {
						Client     map[string]any `json:"client"`
						InboundIDs []int          `json:"inboundIds"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if !reflect.DeepEqual(body.InboundIDs, []int{7}) {
						t.Errorf("inbounds: %v", body.InboundIDs)
					}
					client = body.Client
					if client["tgId"] != float64(0) {
						t.Errorf("modern tgId must be numeric: %v", client["tgId"])
					}
				} else {
					if r.URL.Path != prefix+"/panel/api/inbounds/addClient" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
						t.Errorf("wrong legacy request: %s", r.URL.Path)
					}
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.Form.Get("id") != "7" {
						t.Errorf("id: %v", r.Form)
					}
					var settings struct {
						Clients []map[string]any `json:"clients"`
					}
					if err := json.Unmarshal([]byte(r.Form.Get("settings")), &settings); err != nil {
						t.Error(err)
						return
					}
					if len(settings.Clients) != 1 {
						t.Error("missing client")
						return
					}
					client = settings.Clients[0]
				}
				if client["email"] != "new" || client["enable"] != true || client["flow"] != "xtls-rprx-vision" || client["limitIp"] != float64(2) || client["totalGB"] != float64(12345) {
					t.Errorf("wrong defaults: %v", client)
				}
				expiry, _ := client["expiryTime"].(float64)
				if expiry < float64(time.Now().Add(71*time.Hour).UnixMilli()) || expiry > float64(time.Now().Add(73*time.Hour).UnixMilli()) {
					t.Errorf("expiry: %v", expiry)
				}
				id, _ := client["id"].(string)
				if len(id) != 36 || client["subId"] == "" {
					t.Error("missing generated identifiers")
				}
				ids <- id
				respond(w, `null`)
			})
			result, err := c.AddClient(context.Background(), 0, " new ")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case id := <-ids:
				if result.Email != "new" || result.UUID != id {
					t.Errorf("result: %#v", result)
				}
			default:
				t.Fatal("no create request")
			}
		})
	}
}

func TestLegacySettingsFormatsAndOperations(t *testing.T) {
	for _, encoded := range []bool{true, false} {
		t.Run(fmt.Sprint(encoded), func(t *testing.T) {
			settings := `{"clients":[{"id":"legacy-uuid","email":"alice+vpn@example.com","subId":"legacy-sub","tgId":123}]}`
			if encoded {
				raw, _ := json.Marshal(settings)
				settings = string(raw)
			}
			var deletes atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case prefix + "/panel/api/clients/list":
					w.WriteHeader(404)
				case prefix + "/panel/api/inbounds/get/7":
					respond(w, `{"id":7,"settings":`+settings+`}`)
				case prefix + "/panel/api/inbounds/getClientLinks/7/alice+vpn@example.com":
					respond(w, `["vless://legacy"]`)
				case prefix + "/panel/api/inbounds/7/delClientByEmail/alice+vpn@example.com":
					if r.Method != "POST" {
						t.Error("delete must POST")
					}
					deletes.Add(1)
					respond(w, `null`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(500)
				}
			})
			clients, err := c.ListClients(context.Background(), 7)
			if err != nil || len(clients) != 1 || clients[0].ID != "legacy-uuid" {
				t.Fatalf("legacy clients: %v, %v", clients, err)
			}
			links, err := c.GetClientLinks(context.Background(), 7, "alice+vpn@example.com")
			if err != nil || links.SubscriptionURL != "https://sub.example/sub/legacy-sub" || !reflect.DeepEqual(links.Links, []string{"vless://legacy"}) {
				t.Fatalf("links: %#v, %v", links, err)
			}
			if err := c.DeleteClientByEmail(context.Background(), 7, "alice+vpn@example.com"); err != nil {
				t.Fatal(err)
			}
			if deletes.Load() != 1 {
				t.Fatal("missing legacy delete")
			}
		})
	}
}

func TestModernLinksAndScopedDetach(t *testing.T) {
	for _, emptyLinks := range []bool{false, true} {
		t.Run(fmt.Sprint(emptyLinks), func(t *testing.T) {
			var detaches atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case prefix + "/panel/api/clients/list":
					respond(w, modernRows)
				case prefix + "/panel/api/clients/links/alice+vpn@example.com":
					if emptyLinks {
						respond(w, `[]`)
					} else {
						respond(w, `["vless://one","vless://two"]`)
					}
				case prefix + "/panel/api/clients/alice+vpn@example.com/detach":
					if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
						t.Error("wrong detach method/content-type")
					}
					var body struct {
						InboundIDs []int `json:"inboundIds"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if !reflect.DeepEqual(body.InboundIDs, []int{7}) {
						t.Errorf("must retain other inbound: %v", body)
					}
					detaches.Add(1)
					respond(w, `null`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(500)
				}
			})
			links, err := c.GetClientLinks(context.Background(), 0, "alice+vpn@example.com")
			if err != nil || links.SubscriptionURL != "https://sub.example/sub/sub-42" {
				t.Fatalf("links: %#v, %v", links, err)
			}
			wantLen := 2
			if emptyLinks {
				wantLen = 0
			}
			if len(links.Links) != wantLen {
				t.Errorf("links: %v", links.Links)
			}
			if _, err := c.GetClientLinks(context.Background(), 7, "other"); err == nil {
				t.Error("links outside configured inbound")
			}
			if err := c.DeleteClientByEmail(context.Background(), 7, "other"); err == nil {
				t.Error("deleted outside configured inbound")
			}
			if err := c.DeleteClientByEmail(context.Background(), 0, "alice+vpn@example.com"); err != nil {
				t.Fatal(err)
			}
			if detaches.Load() != 1 {
				t.Fatal("expected exactly one detach")
			}
		})
	}
}

func TestAPIErrorsNeverTriggerWrites(t *testing.T) {
	for _, response := range []struct {
		name   string
		status int
		body   string
	}{
		{"unauthorized", 401, `no`}, {"forbidden", 403, `no`}, {"server", 500, `failure`},
		{"api", 200, `{"success":false,"msg":"denied"}`}, {"html", 200, `<html>login</html>`},
		{"malformed", 200, `{"success":true,"obj":{}}`},
		{"duplicate", 200, `{"success":true,"obj":` + modernRows + `}`},
	} {
		t.Run(response.name, func(t *testing.T) {
			var writes atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != prefix+"/panel/api/clients/list" {
					writes.Add(1)
				}
				w.WriteHeader(response.status)
				fmt.Fprint(w, response.body)
			})
			if _, err := c.AddClient(context.Background(), 7, "alice+vpn@example.com"); err == nil {
				t.Error("expected create error")
			}
			if writes.Load() != 0 {
				t.Fatal("API error triggered another endpoint")
			}
		})
	}
}

func TestFailedMutationsAreNotRetried(t *testing.T) {
	for _, op := range []string{"add", "detach"} {
		for _, status := range []int{404, 405, 500, 200} {
			t.Run(fmt.Sprintf("%s/%d", op, status), func(t *testing.T) {
				var writes atomic.Int32
				c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == prefix+"/panel/api/clients/list" {
						respond(w, modernRows)
						return
					}
					writes.Add(1)
					w.WriteHeader(status)
					fmt.Fprint(w, `{"success":false,"msg":"partial apply"}`)
				})
				var err error
				if op == "add" {
					_, err = c.AddClient(context.Background(), 7, "new")
				} else {
					err = c.DeleteClientByEmail(context.Background(), 7, "alice+vpn@example.com")
				}
				if err == nil || writes.Load() != 1 {
					t.Fatalf("error=%v writes=%d", err, writes.Load())
				}
			})
		}
	}
}

func TestPendingNodeChangesAreReported(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			respond(w, `[]`)
		} else {
			respond(w, `{"nodePending":true}`)
		}
	})
	_, err := c.AddClient(context.Background(), 7, "new")
	if err == nil || !strings.Contains(err.Error(), "synchronization is pending") {
		t.Fatalf("got %v", err)
	}
}
