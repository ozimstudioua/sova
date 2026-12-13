package agent

import (
	"net/url"
	"strings"
)

// privatePages is the nginx pattern of addresses the page cache never keeps.
// A cart or an account is safe without it: such visitors have cookies, and a
// request with cookies passes the cache. This is the second lock, for sites
// that know their visitors some other way. A harmless page that matches is
// only served as before, without the cache.
var privatePages = func() string {
	words := strings.Fields(`
		wp-admin wp-login wp-json wp-cron wp-signup wp-activate xmlrpc admin administrator
		login log-in logout log-out signin sign-in signup sign-up register registration auth oauth sso
		account my-account accounts profile cabinet kabinet user users member members dashboard panel
		cart basket bag checkout order orders payment pay thank-you wishlist favorites favourites compare
		password reset verify confirm activate unsubscribe preview draft api graphql private download downloads
		koshyk koshik korzina korzyna oformlennya oformlennia oformlenie zamovlennya zamovlennia zakaz
		mij-akaunt miy-akaunt moj-akkaunt vhid vkhid vhod vykhid reyestratsiya reiestratsiia registraciya
		кошик корзина кабінет кабинет вхід вход вихід реєстрація регистрация оформлення оформление
		замовлення заказ оплата мій-акаунт акаунт профіль обране порівняння`)
	for i, w := range words {
		words[i] = url.PathEscape(w)
	}
	return `~*/(?:` + strings.Join(words, "|") + `)(?:[-_.][^/?]*)?(?:[/?]|$)`
}()
