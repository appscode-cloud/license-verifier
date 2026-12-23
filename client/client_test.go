/*
Copyright AppsCode Inc. and Contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const (
	v1Path = "/api/v1/license/issue"
	v2Path = "/api/v2/akp.contract.v2.LicenseService/IssueLicense"
)

type reply struct {
	status int
	body   string
}

func TestAcquireLicense(t *testing.T) {
	const (
		v1OK = `{"contract":{"id":"7","startTimestamp":"2026-12-01T00:00:00Z","expiryTimestamp":"2027-12-01T00:00:00Z"},"license":"bGlj"}`
		v2OK = `{"license":{"contractId":"7","startTime":"2026-12-01T00:00:00Z","expiryTime":"2027-12-01T00:00:00.5Z","license":"bGlj"}}`
	)
	tests := []struct {
		name       string
		v1, v2     reply
		paths      []string
		contract   string
		wantStatus int
	}{
		{"v2", reply{404, ""}, reply{200, v2OK}, []string{v2Path}, "7", 0},
		{"v2 without a contract", reply{404, ""}, reply{200, `{"license":{"license":"bGlj"}}`}, []string{v2Path}, "", 0},
		{"no v2 route, plain text 404", reply{200, v1OK}, reply{404, "404 page not found"}, []string{v2Path, v1Path}, "7", 0},
		{"no v2 route, JSON 404", reply{200, v1OK}, reply{404, `{"message":"Not Found"}`}, []string{v2Path, v1Path}, "7", 0},
		{"no v2 route, v1 refuses", reply{403, "no"}, reply{404, ""}, []string{v2Path, v1Path}, "", 403},
		{"v2 answers not found", reply{200, v1OK}, reply{404, `{"code":"not_found","message":"no"}`}, []string{v2Path}, "", 404},
		{"v2 refuses", reply{200, v1OK}, reply{403, `{"code":"permission_denied"}`}, []string{v2Path}, "", 403},
		{"v2 unauthenticated", reply{200, v1OK}, reply{401, `{"code":"unauthenticated"}`}, []string{v2Path}, "", 401},
		{"v2 fails", reply{200, v1OK}, reply{500, `{"code":"internal"}`}, []string{v2Path}, "", 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
					r.Header.Get("Authorization") != "Bearer tok" || r.UserAgent() != "license-proxyserver/v1" {
					t.Errorf("unexpected request %s %v", r.Method, r.Header)
				}
				data, _ := io.ReadAll(r.Body)
				var req issueLicenseRequest
				if err := json.Unmarshal(data, &req); err != nil || req.Cluster != "c1" || !reflect.DeepEqual(req.Features, []string{"kubedb"}) {
					t.Errorf("unexpected body %s", data)
				}
				out := tt.v1
				if r.URL.Path == v2Path {
					out = tt.v2
				}
				w.WriteHeader(out.status)
				_, _ = io.WriteString(w, out.body)
			}))
			defer srv.Close()

			c, err := NewClient(srv.URL, "tok", "c1", nil, false, "license-proxyserver/v1")
			if err != nil {
				t.Fatal(err)
			}
			lic, contract, err := c.AcquireLicense([]string{"kubedb"})
			if !reflect.DeepEqual(paths, tt.paths) {
				t.Errorf("called %v, want %v", paths, tt.paths)
			}
			if tt.wantStatus != 0 {
				if s, ok := err.(apierrors.APIStatus); !ok || int(s.Status().Code) != tt.wantStatus {
					t.Fatalf("got error %v, want status %d", err, tt.wantStatus)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(lic) != "lic" {
				t.Errorf("got license %q", lic)
			}
			if tt.contract == "" {
				if contract != nil {
					t.Errorf("got contract %v, want none", contract)
				}
				return
			}
			if contract == nil || contract.ID != tt.contract ||
				!contract.StartTimestamp.UTC().Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
				contract.ExpiryTimestamp.UTC().Year() != 2027 {
				t.Errorf("got contract %+v", contract)
			}
		})
	}
}
