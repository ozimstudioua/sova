package panel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFixCMSRisk(t *testing.T) {
	for _, c := range []struct{ cms, root, path, want string }{
		{"wordpress", ".", "wp-includes/general-template.php", riskCore},
		{"wordpress", ".", "index.php", riskCore},
		{"wordpress", ".", "robots.txt", ""},
		{"wordpress", ".", "wp-content/plugins/yoast/x.php", riskExtension},
		{"wordpress", ".", "wp-content/mu-plugins/sova-fixes.php", ""},
		{"wordpress", ".", "wp-content/themes/astra/header.php", riskTheme},
		{"wordpress", "blog", "blog/wp-admin/x.php", riskCore},
		{"wordpress", "blog", "index.php", ""},
		{"joomla", ".", "templates/cassiopeia/index.php", riskTheme},
		{"joomla", ".", "templates/cassiopeia/html/com_content/article/default.php", ""},
		{"joomla", ".", "components/com_content/x.php", riskExtension},
		{"joomla", ".", "libraries/src/x.php", riskCore},
		{"drupal", "web", "web/core/x.php", riskCore},
		{"drupal", "web", "web/themes/custom/shop/page.html.twig", ""},
		{"drupal", "web", "web/modules/contrib/seo/x.php", riskExtension},
		{"opencart", ".", "catalog/controller/common/header.php", riskCore},
		{"opencart", ".", "system/sova_fixes.ocmod.xml", ""},
		{"opencart", ".", "catalog/view/theme/default/template/common/header.twig", riskTheme},
		{"prestashop", ".", "override/classes/Meta.php", ""},
		{"prestashop", ".", "themes/classic/templates/page.tpl", riskTheme},
		{"prestashop", ".", "classes/Meta.php", riskCore},
	} {
		if got, _ := (&fixCMS{c.cms, c.root}).risk(c.path); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.cms, c.path, got, c.want)
		}
	}
	for _, m := range fixCMSMarks {
		if fixCMSGuide[m.name] == "" || fixCMSTitle[m.name] == "" {
			t.Error("no guide for", m.name)
		}
	}
}

func TestFixWordPress(t *testing.T) {
	s, _ := twoClients(t)
	memAgent(t, s, map[string]string{
		"wp-includes/version.php":               "<?php",
		"wp-content/plugins/seo/seo.php":        "<?php // head",
		"wp-content/themes/astra/style.css":     "/*\nTheme Name: Astra\n*/",
		"wp-content/themes/astra/header.php":    "<html><head></head>",
		"wp-content/themes/shop/style.css":      "/*\n * Theme Name: Shop\n * Template: astra\n */",
		"wp-content/themes/shop/header.php":     "<html><head></head>",
		"wp-content/themes/astra/single.php":    "<h2>",
		"wp-content/themes/astra/functions.php": "<?php",
	})
	ctx := context.Background()
	j := &fixJob{site: 1, user: 7, owner: "anna", within: "www/anna.com", php: "8.3", status: "running", files: map[string]*fixFile{}}
	j.cms = s.detectFixCMS(ctx, j, ".", ".")
	if j.cms == nil || j.cms.name != "wordpress" || !strings.Contains(j.cms.brief(), "mu-plugins") {
		t.Fatal(j.cms)
	}
	call := func(name, args string, failed bool, want string) {
		t.Helper()
		if text, bad := s.fixTool(ctx, j, name, json.RawMessage(args)); bad != failed || !strings.Contains(text, want) {
			t.Fatalf("%s %s: %v %q", name, args, bad, text)
		}
	}
	edit := func(p string) string { return `{"path":"` + p + `","old_text":"head","new_text":"HEAD"}` }
	call("edit_file", edit("wp-content/plugins/seo/seo.php"), true, "mu-plugins")
	call("edit_file", edit("wp-includes/version.php"), true, "CMS itself")
	call("create_file", `{"path":"wp-content/plugins/seo/extra.php","content":"<?php"}`, true, "extension")
	call("create_file", `{"path":"wp-content/mu-plugins/sova-fixes.php","content":"<?php"}`, false, "new file")
	call("edit_file", `{"path":"wp-content/themes/astra/single.php","old_text":"<h2>","new_text":"<h1>"}`, false, "overwrite")
	call("edit_file", `{"path":"wp-content/themes/shop/header.php","old_text":"</head>","new_text":"<x></head>"}`, false, "Staged")
	call("edit_file", `{"path":"wp-content/themes/shop/style.css","old_text":"Shop","new_text":"X"}`, true, "never .htaccess")
	// A new child theme is this site's own, its style.css included.
	call("create_file", `{"path":"wp-content/themes/astra-child/style.css","content":"/*\nTemplate: astra\n*/"}`, false, "new file")
	call("create_file", `{"path":"wp-content/themes/astra-child/functions.php","content":"<?php"}`, false, "new file")
	snap := j.snapshot()
	if snap.CMS != "WordPress" {
		t.Fatal(snap.CMS)
	}
	for _, c := range snap.Changes {
		if want := map[bool]string{true: riskTheme}[c.Path == "wp-content/themes/astra/single.php"]; c.Risk != want {
			t.Error(c.Path, c.Risk)
		}
	}
	// PHP refuses a file: the model corrects it before the owner sees it.
	j.files["wp-content/mu-plugins/sova-fixes.php"].After = "<?php broken("
	call("finish", `{"summary":"x"}`, true, "PHP does not accept wp-content/mu-plugins/sova-fixes.php")
	j.files["wp-content/mu-plugins/sova-fixes.php"].After = "<?php"
	call("finish", `{"summary":"x"}`, false, "Done")
}
