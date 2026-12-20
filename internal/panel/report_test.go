package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func reportGet(t *testing.T, h func(w http.ResponseWriter, r *http.Request), u *User, query string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("GET", "https://panel.example/x?"+query, nil)
	w := httptest.NewRecorder()
	h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	return w.Code, w.Body.String()
}

// The owner's report counts the owner's money only; a shop's money shows
// in the Billing Pro report, and a reseller sees nothing but their shop.
func TestBillingReportsKeepMoneyApart(t *testing.T) {
	s, _ := twoClients(t)
	enableTestShop(t, s)
	now := time.Now().Unix()
	s.must(t, "INSERT INTO billing_shops(id,reseller,capacity,title) VALUES(42,8,5,'Shop')")
	s.must(t, "INSERT INTO users(id,login,role,password_hash,shop) VALUES(20,'shopclient','user','x',42),(21,'gone','user','x',NULL)")
	s.must(t, `INSERT INTO payments(user_id,months,amount,currency,paid_until,note,created_by,created_at) VALUES
		(7,1,10000,'UAH',0,'=SUM(A1)','root',?),(8,1,3000,'UAH',0,'','root',?),(20,1,777700,'UAH',0,'','other',?),(21,1,500,'UAH',0,'','root',?)`, now, now, now, now)
	s.must(t, "DELETE FROM users WHERE id=21")

	code, own := reportGet(t, s.handleReport, payAdmin, "")
	if code != 200 || strings.Contains(own, "7777") || strings.Contains(own, "shopclient") {
		t.Fatal(code, own)
	}
	var r struct {
		Totals []struct {
			Currency  string
			Received  int
			Resellers int
			Payments  int
		}
	}
	_ = json.Unmarshal([]byte(own), &r)
	// anna 100 + the shop's owner 30 for their plan + the deleted 5.
	if len(r.Totals) != 1 || r.Totals[0].Received != 13500 || r.Totals[0].Resellers != 3000 || r.Totals[0].Payments != 3 {
		t.Fatal(own)
	}
	code, csv := reportGet(t, s.handleReport, payAdmin, "format=csv&kind=payments")
	if code != 200 || !strings.Contains(csv, "'=SUM(A1)") || !strings.Contains(csv, "100.00") || strings.Contains(csv, "shopclient") {
		t.Fatal(code, csv)
	}

	code, shop := reportGet(t, s.handleShopReport, payAdmin, "shop=42")
	if code != 200 || !strings.Contains(shop, "shopclient") || strings.Contains(shop, "anna") {
		t.Fatal(code, shop)
	}
	if code, all := reportGet(t, s.handleShopReport, payAdmin, ""); code != 200 || !strings.Contains(all, `"key":"Shop"`) {
		t.Fatal(code, all)
	}
	if code, _ := reportGet(t, s.handleShopReport, payAdmin, "shop=9"); code != 404 {
		t.Fatal(code)
	}
	// The reseller asks for another shop: still their own.
	code, mine := reportGet(t, s.handleShopReport, payOther, "shop=1")
	if code != 200 || !strings.Contains(mine, "shopclient") || strings.Contains(mine, "anna") {
		t.Fatal(code, mine)
	}
	if code, _ := reportGet(t, s.handleShopReport, payUser, ""); code != 403 {
		t.Fatal(code)
	}
	if code, _ := reportGet(t, s.handleReport, payAdmin, "from=2026-05-01&to=2026-04-01"); code != 400 {
		t.Fatal(code)
	}
}
