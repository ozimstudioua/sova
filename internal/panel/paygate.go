package panel

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The payment systems: how to open a payment there and how to ask whether
// the money came. What they or the client's browser say on their own is
// never believed; the answer to our own request, signed or authorised with
// the hoster's key, is.

// Variables so tests can stand in for the services.
var (
	liqpayBase        = "https://www.liqpay.ua"
	monoBase          = "https://api.monobank.ua"
	paypalBase        = "https://api-m.paypal.com"
	paypalSandboxBase = "https://api-m.sandbox.paypal.com"
	nbuURL            = "https://bank.gov.ua/NBUStatService/v1/statdirectory/exchange?json"
	payClient         = &http.Client{Timeout: 15 * time.Second}
)

type payKeys struct {
	On      bool   `json:"on"`
	ID      string `json:"id"`     // LiqPay public key, PayPal client id
	Secret  string `json:"secret"` // LiqPay private key, monopay token, PayPal secret
	Sandbox bool   `json:"sandbox"`
}

var payProviders = []string{"liqpay", "mono", "paypal"}

var payLabels = map[string]string{"liqpay": "LiqPay", "mono": "monopay", "paypal": "PayPal"}

// test: no real money moves with these keys.
func (k payKeys) test(provider string) bool {
	return (provider == "liqpay" && strings.HasPrefix(k.ID, "sandbox_")) || (provider == "paypal" && k.Sandbox)
}

func (k payKeys) complete(provider string) bool {
	return k.Secret != "" && (k.ID != "" || provider == "mono")
}

// payError is a refusal worth showing to the administrator.
type payError struct{ what string }

func (e payError) Error() string { return e.what }

var (
	errPayKeys    = payError{"keys"}        // the provider does not know these keys
	errPayOffline = payError{"unreachable"} // no answer
)

// payCall sends a request and reads the answer as JSON into out, whatever
// its status, which is returned.
func payCall(ctx context.Context, method, u string, h map[string]string, body io.Reader, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "sova-panel")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := payClient.Do(req)
	if err != nil {
		return 0, errPayOffline
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, errPayOffline
	}
	if out != nil && json.Unmarshal(raw, out) != nil && resp.StatusCode < 300 {
		return resp.StatusCode, errPayOffline
	}
	return resp.StatusCode, nil
}

// payState is the provider's answer about one payment.
type payState struct {
	Status   string // pending | paid | failed
	Amount   int    // hundredths
	Currency string
}

type payOrder struct {
	Key      string
	Ref      string
	Amount   int
	Currency string
	Text     string
	Back     string // the client returns here
	Hook     string // the provider calls here
	Lang     string
}

func decimal(v int) string { return fmt.Sprintf("%d.%02d", v/100, v%100) }

func hundredths(v float64) int { return int(math.Round(v * 100)) }

// openPayment starts a payment and gives the provider's id and the address
// to send the client to.
func openPayment(ctx context.Context, provider string, k payKeys, o payOrder) (ref, link string, err error) {
	switch provider {
	case "liqpay":
		data, sign := liqpaySign(k, map[string]any{
			"action": "pay", "amount": json.Number(decimal(o.Amount)), "currency": o.Currency, "description": o.Text, "order_id": o.Key,
			"language": o.Lang, "result_url": o.Back, "server_url": o.Hook, "expired_date": time.Now().UTC().Add(24 * time.Hour).Format("2006-01-02 15:04:05"),
		})
		return o.Key, liqpayBase + "/api/3/checkout?" + url.Values{"data": {data}, "signature": {sign}}.Encode(), nil
	case "mono":
		body, _ := json.Marshal(map[string]any{
			"amount": o.Amount, "ccy": 980, "redirectUrl": o.Back, "webHookUrl": o.Hook, "validity": 24 * 3600,
			"merchantPaymInfo": map[string]string{"reference": o.Key, "destination": o.Text},
		})
		var out struct {
			InvoiceID string `json:"invoiceId"`
			PageURL   string `json:"pageUrl"`
		}
		code, err := payCall(ctx, "POST", monoBase+"/api/merchant/invoice/create", map[string]string{"X-Token": k.Secret, "Content-Type": "application/json"}, bytes.NewReader(body), &out)
		if err != nil {
			return "", "", err
		}
		if code == 401 || code == 403 {
			return "", "", errPayKeys
		}
		if code != 200 || out.InvoiceID == "" || !strings.HasPrefix(out.PageURL, "https://") {
			return "", "", fmt.Errorf("monopay: HTTP %d", code)
		}
		return out.InvoiceID, out.PageURL, nil
	case "paypal":
		tok, err := paypalToken(ctx, k)
		if err != nil {
			return "", "", err
		}
		body, _ := json.Marshal(map[string]any{
			"intent": "CAPTURE",
			"purchase_units": []any{map[string]any{"custom_id": o.Key, "description": cutRunes(o.Text, 120),
				"amount": map[string]string{"currency_code": o.Currency, "value": decimal(o.Amount)}}},
			"payment_source": map[string]any{"paypal": map[string]any{"experience_context": map[string]string{
				"user_action": "PAY_NOW", "shipping_preference": "NO_SHIPPING", "return_url": o.Back, "cancel_url": o.Back}}},
		})
		var out paypalOrder
		code, err := payCall(ctx, "POST", paypalHost(k)+"/v2/checkout/orders", map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json", "PayPal-Request-Id": o.Key}, bytes.NewReader(body), &out)
		if err != nil {
			return "", "", err
		}
		for _, l := range out.Links {
			if (l.Rel == "payer-action" || l.Rel == "approve") && strings.HasPrefix(l.Href, "https://") && out.ID != "" {
				return out.ID, l.Href, nil
			}
		}
		return "", "", fmt.Errorf("PayPal: HTTP %d %s", code, out.Name)
	}
	return "", "", errors.New("unknown provider")
}

// askPayment asks the provider about a payment. A PayPal payment the client
// has approved is taken only when take is set.
func askPayment(ctx context.Context, provider string, k payKeys, o payOrder, take bool) (payState, error) {
	pending := payState{Status: "pending"}
	switch provider {
	case "liqpay":
		data, sign := liqpaySign(k, map[string]any{"action": "status", "order_id": o.Key})
		var out struct {
			Status   string  `json:"status"`
			Amount   float64 `json:"amount"`
			Currency string  `json:"currency"`
			OrderID  string  `json:"order_id"`
			Err      string  `json:"err_code"`
			Code     string  `json:"code"`
		}
		code, err := payCall(ctx, "POST", liqpayBase+"/api/request", map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			strings.NewReader(url.Values{"data": {data}, "signature": {sign}}.Encode()), &out)
		if err != nil || code != 200 {
			return pending, cmpErr(err, code)
		}
		if out.Status == "" || liqpayBadKeys(out.Err, out.Code) {
			return pending, errPayKeys
		}
		switch out.Status {
		case "success", "wait_compensation", "sandbox":
			if out.OrderID != o.Key || (out.Status == "sandbox" && !k.test("liqpay")) {
				return pending, errors.New("LiqPay: another order")
			}
			return payState{"paid", hundredths(out.Amount), out.Currency}, nil
		case "failure", "reversed":
			return payState{Status: "failed"}, nil
		}
		return pending, nil // not started, under way, or under review there
	case "mono":
		var out struct {
			InvoiceID string `json:"invoiceId"`
			Status    string `json:"status"`
			Amount    int    `json:"amount"`
			Ccy       int    `json:"ccy"`
		}
		code, err := payCall(ctx, "GET", monoBase+"/api/merchant/invoice/status?invoiceId="+url.QueryEscape(o.Ref), map[string]string{"X-Token": k.Secret}, nil, &out)
		if err != nil || code != 200 {
			return pending, cmpErr(err, code)
		}
		switch out.Status {
		case "success":
			if out.InvoiceID != o.Ref || out.Ccy != 980 {
				return pending, errors.New("monopay: another invoice")
			}
			return payState{"paid", out.Amount, "UAH"}, nil
		case "failure", "reversed", "expired":
			return payState{Status: "failed"}, nil
		}
		return pending, nil
	case "paypal":
		tok, err := paypalToken(ctx, k)
		if err != nil {
			return pending, err
		}
		h := map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}
		at := paypalHost(k) + "/v2/checkout/orders/" + url.PathEscape(o.Ref)
		var out paypalOrder
		code, err := payCall(ctx, "GET", at, h, nil, &out)
		if err != nil {
			return pending, err
		}
		if code == 404 {
			return payState{Status: "failed"}, nil // an order nobody approved is gone after some hours
		}
		if code == 200 && out.Status == "APPROVED" {
			if !take {
				return payState{Status: "failed"}, nil
			}
			h["PayPal-Request-Id"] = o.Key + "-c" // asked twice, it is taken once
			h["Prefer"] = "return=representation"
			out = paypalOrder{}
			if code, err = payCall(ctx, "POST", at+"/capture", h, strings.NewReader("{}"), &out); err != nil {
				return pending, err
			}
		}
		if code/100 != 2 {
			return pending, fmt.Errorf("PayPal: HTTP %d %s", code, out.Name)
		}
		if out.Status != "COMPLETED" || out.ID != o.Ref || len(out.Units) != 1 || len(out.Units[0].Payments.Captures) == 0 {
			return pending, nil
		}
		c := out.Units[0].Payments.Captures[0]
		switch c.Status {
		case "COMPLETED":
			v, err := strconv.ParseFloat(c.Amount.Value, 64)
			if err != nil {
				return pending, err
			}
			return payState{"paid", hundredths(v), c.Amount.Currency}, nil
		case "DECLINED", "FAILED", "REFUNDED":
			return payState{Status: "failed"}, nil
		}
		return pending, nil // PayPal still holds it
	}
	return pending, errors.New("unknown provider")
}

func cmpErr(err error, code int) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("HTTP %d", code)
}

// checkPayKeys asks the provider whether it knows the keys.
func checkPayKeys(ctx context.Context, provider string, k payKeys) error {
	switch provider {
	case "liqpay":
		data, sign := liqpaySign(k, map[string]any{"action": "status", "order_id": "sova-check"})
		var out struct {
			Err  string `json:"err_code"`
			Code string `json:"code"`
		}
		if _, err := payCall(ctx, "POST", liqpayBase+"/api/request", map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			strings.NewReader(url.Values{"data": {data}, "signature": {sign}}.Encode()), &out); err != nil {
			return err
		}
		// No such order is the right answer; anything about the key is not.
		if liqpayBadKeys(out.Err, out.Code) {
			return errPayKeys
		}
		return nil
	case "mono":
		code, err := payCall(ctx, "GET", monoBase+"/api/merchant/details", map[string]string{"X-Token": k.Secret}, nil, nil)
		if err != nil {
			return err
		}
		if code >= 500 || code == 429 {
			return errPayOffline
		}
		if code != 200 {
			return errPayKeys
		}
		return nil
	case "paypal":
		_, err := paypalToken(ctx, k)
		return err
	}
	return errors.New("unknown provider")
}

// ---- LiqPay ----

// liqpayBadKeys: the answer is about the keys, not about the payment.
func liqpayBadKeys(errCode, code string) bool {
	for _, bad := range []string{"public_key", "signature", "shop"} {
		if strings.Contains(errCode+" "+code, bad) {
			return true
		}
	}
	return false
}

func liqpaySign(k payKeys, v map[string]any) (data, signature string) {
	v["version"], v["public_key"] = 7, k.ID
	raw, _ := json.Marshal(v)
	data = base64.StdEncoding.EncodeToString(raw)
	sum := sha3.Sum256([]byte(k.Secret + data + k.Secret))
	return data, base64.StdEncoding.EncodeToString(sum[:])
}

// ---- PayPal ----

type paypalOrder struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Name   string `json:"name"` // of an error
	Links  []struct {
		Href string `json:"href"`
		Rel  string `json:"rel"`
	} `json:"links"`
	Units []struct {
		Payments struct {
			Captures []struct {
				Status string `json:"status"`
				Amount struct {
					Currency string `json:"currency_code"`
					Value    string `json:"value"`
				} `json:"amount"`
			} `json:"captures"`
		} `json:"payments"`
	} `json:"purchase_units"`
}

func paypalHost(k payKeys) string {
	if k.Sandbox {
		return paypalSandboxBase
	}
	return paypalBase
}

func paypalToken(ctx context.Context, k payKeys) (string, error) {
	var out struct {
		Token string `json:"access_token"`
	}
	code, err := payCall(ctx, "POST", paypalHost(k)+"/v1/oauth2/token", map[string]string{
		"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(k.ID+":"+k.Secret)), "Content-Type": "application/x-www-form-urlencoded",
	}, strings.NewReader("grant_type=client_credentials"), &out)
	if err != nil {
		return "", err
	}
	if code == 400 || code == 401 || code == 403 {
		return "", errPayKeys
	}
	if code != 200 || out.Token == "" {
		return "", errPayOffline
	}
	return out.Token, nil
}

// ---- currency ----

// isoCurrency reads the currency the administrator typed; "" when it is
// none the payment systems or the bank's rates know.
func isoCurrency(v string) string {
	switch v = strings.ToUpper(strings.Trim(strings.TrimSpace(v), ".")); v {
	case "ГРН", "₴", "ГРИВНЯ", "ГРИВЕНЬ", "ГРИВНІ":
		return "UAH"
	case "€", "ЄВРО":
		return "EUR"
	case "$", "ДОЛАР", "ДОЛ":
		return "USD"
	case "ZŁ", "ZL":
		return "PLN"
	case "£":
		return "GBP"
	case "UAH", "EUR", "USD", "PLN", "GBP", "CZK":
		return v
	}
	return ""
}

// priceCurrency is how the currencies prices can be in are written; "" for
// any other.
func priceCurrency(v string) string {
	return map[string]string{"UAH": "грн", "USD": "$", "EUR": "€"}[isoCurrency(v)]
}

// chargeCurrency is what a provider is asked to charge for a price in cur.
func chargeCurrency(provider, cur string) string {
	switch provider {
	case "liqpay":
		if cur == "EUR" || cur == "USD" {
			return cur
		}
	case "mono":
		// Its documentation promises no currency but the hryvnia.
	case "paypal":
		if cur != "UAH" {
			return cur
		}
		return "EUR" // PayPal has no hryvnia
	}
	return "UAH"
}

var nbu struct {
	sync.Mutex
	rates map[string]float64
	next  time.Time
}

// rate is how many hryvnias the National Bank gives for one unit.
func rate(ctx context.Context, cur string) (float64, bool) {
	if cur == "UAH" {
		return 1, true
	}
	nbu.Lock()
	defer nbu.Unlock()
	if time.Now().After(nbu.next) {
		nbu.next = time.Now().Add(10 * time.Minute)
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var list []struct {
			CC   string  `json:"cc"`
			Rate float64 `json:"rate"`
		}
		if code, err := payCall(ctx, "GET", nbuURL, nil, nil, &list); err == nil && code == 200 && len(list) > 0 {
			m := map[string]float64{}
			for _, x := range list {
				if x.Rate > 0 {
					m[x.CC] = x.Rate
				}
			}
			nbu.rates, nbu.next = m, time.Now().Add(12*time.Hour)
		}
	}
	r, ok := nbu.rates[cur]
	return r, ok
}

// chargeRate: units of `to` for one unit of `from`.
func chargeRate(ctx context.Context, from, to string) (float64, bool) {
	if from == to {
		return 1, true
	}
	a, ok1 := rate(ctx, from)
	b, ok2 := rate(ctx, to)
	if !ok1 || !ok2 {
		return 0, false
	}
	return a / b, true
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
