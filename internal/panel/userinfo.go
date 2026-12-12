package panel

import (
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Who a user is: the name and the phone, all optional. Mail addresses the
// user by the name when there is one.

const maxNamePart = 60

var phoneRe = regexp.MustCompile(`^\+?[0-9][0-9 ().-]{4,28}[0-9]$`)

// cleanName trims a first or last name; false when it cannot be one.
func cleanName(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxNamePart || strings.ContainsAny(s, "<>\"@{}") ||
		strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", false
	}
	return s, true
}

func cleanPhone(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	return s, s == "" || phoneRe.MatchString(s)
}

func cleanEmail(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", true
	}
	a, err := mail.ParseAddress(s)
	return s, err == nil && a.Address == s && len(s) <= 254
}

// userInfo is what a request may say about a user; nil: not mentioned.
type userInfo struct {
	FirstName *string `json:"first_name"`
	LastName  *string `json:"last_name"`
	Phone     *string `json:"phone"`
	Email     *string `json:"email"`
	Lang      *string `json:"lang"`
}

// clean puts the values in order; the code of the error, or "".
func (in *userInfo) clean() string {
	for _, f := range []struct {
		v    *string
		f    func(string) (string, bool)
		code string
	}{{in.FirstName, cleanName, "invalid_name"}, {in.LastName, cleanName, "invalid_name"}, {in.Phone, cleanPhone, "invalid_phone"}, {in.Email, cleanEmail, "invalid_email"}} {
		if f.v == nil {
			continue
		}
		v, ok := f.f(*f.v)
		if !ok {
			return f.code
		}
		*f.v = v
	}
	if in.Lang != nil && *in.Lang != "uk" && *in.Lang != "en" {
		return "bad_request"
	}
	return ""
}

// sets are the columns to write, in order.
func (in *userInfo) sets() (cols []string, args []any) {
	for _, f := range []struct {
		col string
		v   *string
	}{{"first_name", in.FirstName}, {"last_name", in.LastName}, {"phone", in.Phone}, {"email", in.Email}, {"lang", in.Lang}} {
		if f.v != nil {
			cols, args = append(cols, f.col), append(args, *f.v)
		}
	}
	return cols, args
}

func fullName(first, last string) string { return strings.TrimSpace(first + " " + last) }

// splitName is an order's one field as first and last name.
func splitName(s string) (first, last string) {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune("<>\"@{}", r) || (!unicode.IsPrint(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, s)
	first, last, _ = strings.Cut(strings.Join(strings.Fields(s), " "), " ")
	cut := func(v string) string {
		if r := []rune(v); len(r) > maxNamePart {
			return strings.TrimSpace(string(r[:maxNamePart]))
		}
		return v
	}
	return cut(first), cut(last)
}

// mailTo is an address with the person's name, for the To header.
func mailTo(name, email string) string {
	if name == "" {
		return email
	}
	return (&mail.Address{Name: name, Address: email}).String()
}

// greeting opens a letter: with the name when it is known.
func greeting(lang, name string) string {
	if name == "" {
		return tr(lang, "mail.hello")
	}
	return tr(lang, "mail.hello_name", name)
}
