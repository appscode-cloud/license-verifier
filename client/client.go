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
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"

	"go.bytebuilders.dev/license-verifier/apis/licenses"
	"go.bytebuilders.dev/license-verifier/apis/licenses/v1alpha1"
	"go.bytebuilders.dev/license-verifier/info"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"moul.io/http2curl/v2"
)

type Client struct {
	url        string
	v2URL      string
	token      string
	clusterUID string
	caCert     []byte
	client     *http.Client
	userAgent  string
}

func NewClient(baseURL, token, clusterUID string, caCert []byte, insecureSkipVerifyTLS bool, userAgent string) (*Client, error) {
	u, err := info.LicenseIssuerAPIEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	v2URL, err := info.LicenseIssuerV2APIEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	c := &Client{
		url:        u,
		v2URL:      v2URL,
		token:      token,
		clusterUID: clusterUID,
		caCert:     caCert,
		client:     http.DefaultClient,
		userAgent:  userAgent,
	}
	if len(caCert) > 0 || insecureSkipVerifyTLS {
		tlsConfig := &tls.Config{
			InsecureSkipVerify: insecureSkipVerifyTLS,
		}
		if len(c.caCert) > 0 {
			caCertPool := x509.NewCertPool()
			if !caCertPool.AppendCertsFromPEM(c.caCert) {
				return nil, errors.New("no valid certificate found in caCert")
			}
			tlsConfig.RootCAs = caCertPool
		}
		c.client = &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}}
	}
	return c, nil
}

type issueLicenseRequest struct {
	Cluster  string   `json:"cluster"`
	Features []string `json:"features"`
}

func (c *Client) AcquireLicense(features []string) ([]byte, *v1alpha1.Contract, error) {
	data, err := json.Marshal(issueLicenseRequest{
		Cluster:  c.clusterUID,
		Features: features,
	})
	if err != nil {
		return nil, nil, err
	}

	status, body, err := c.post(c.v2URL, data)
	if err != nil {
		return nil, nil, err
	}
	// A platform older than the v2 API has only the v1 route.
	if status == http.StatusNotFound && !isConnectError(body) {
		return c.acquireLicenseV1(data)
	}
	if status != http.StatusOK {
		return nil, nil, responseError(status, body)
	}

	var out struct {
		License struct {
			ContractID string      `json:"contractId"`
			StartTime  metav1.Time `json:"startTime"`
			ExpiryTime metav1.Time `json:"expiryTime"`
			License    []byte      `json:"license"`
		} `json:"license"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, nil, err
	}
	var contract *v1alpha1.Contract
	if out.License.ContractID != "" {
		contract = &v1alpha1.Contract{
			ID:              out.License.ContractID,
			StartTimestamp:  out.License.StartTime,
			ExpiryTimestamp: out.License.ExpiryTime,
		}
	}
	return out.License.License, contract, nil
}

func (c *Client) acquireLicenseV1(data []byte) ([]byte, *v1alpha1.Contract, error) {
	status, body, err := c.post(c.url, data)
	if err != nil {
		return nil, nil, err
	}
	if status != http.StatusOK {
		return nil, nil, responseError(status, body)
	}

	lc := struct {
		Contract *v1alpha1.Contract `json:"contract,omitempty"`
		License  []byte             `json:"license"`
	}{}
	if err := json.Unmarshal(body, &lc); err != nil {
		return nil, nil, err
	}
	return lc.License, lc.Contract, nil
}

// isConnectError tells an error of the v2 method, which has a code, from the 404 of a missing route.
func isConnectError(body []byte) bool {
	var e struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(body, &e) == nil && e.Code != ""
}

func responseError(status int, body []byte) error {
	return apierrors.NewGenericServerResponse(
		status,
		http.MethodPost,
		schema.GroupResource{Group: licenses.GroupName, Resource: "License"},
		"",
		string(body),
		0,
		false,
	)
}

func (c *Client) post(url string, data []byte) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	// add authorization header to the req
	if c.token != "" {
		req.Header.Add("Authorization", "Bearer "+c.token)
	}
	if klog.V(8).Enabled() {
		command, _ := http2curl.GetCurlCommand(req)
		klog.V(8).Infoln(command.String())
	}

	resp, err := c.client.Do(req)
	if err != nil {
		var ce *tls.CertificateVerificationError
		if errors.As(err, &ce) {
			klog.ErrorS(err, "UnverifiedCertificates")
			for _, cert := range ce.UnverifiedCertificates {
				klog.Errorln(string(encodeCertPEM(cert)))
			}
		}
		return 0, nil, err
	}
	defer resp.Body.Close() // nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}

	return resp.StatusCode, body, nil
}

func encodeCertPEM(cert *x509.Certificate) []byte {
	block := pem.Block{
		Type:  "CERTIFICATE",
		Bytes: cert.Raw,
	}
	return pem.EncodeToMemory(&block)
}
