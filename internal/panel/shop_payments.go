package panel

import (
	"net/http"
	"strconv"
)

func merchantKey(shop int64) string {
	if shop == 0 {
		return payOnlineKey
	}
	return payOnlineKey + "_" + strconv.FormatInt(shop, 10)
}

func (s *Server) merchant(shop int64) PayOnline {
	p := PayOnline{Manual: true}
	s.getSetting(merchantKey(shop), &p)
	return p
}

func (s *Server) clientMerchant(uid int64) int64 {
	var id int64
	if s.db.QueryRow("SELECT coalesce(shop,0) FROM users WHERE id=?", uid).Scan(&id) != nil {
		return -1
	}
	return id
}

func merchantBilling(b BillingSettings, shop int64, p PayOnline) BillingSettings {
	if !p.Manual {
		b.Message = ""
		return b
	}
	if shop != 0 {
		b.Message = "Тариф «{plan}» — {price} на місяць. Реквізити для оплати запитайте в підтримки."
		if p.Message != "" {
			b.Message = p.Message
		}
	}
	return b
}

func (s *Server) shopPayment(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		shopAccess.RLock()
		defer shopAccess.RUnlock()
		u := userFrom(r)
		if u.Guest || u.IsAdmin() || !s.moduleAllowed(u, "billingpro") || s.shopID(u.ID) == 0 {
			apiError(w, 403, "forbidden")
			return
		}
		h(w, r)
	}
}
