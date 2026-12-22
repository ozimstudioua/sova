package panel

import (
	"context"
	"path"
	"regexp"
	"strings"
	"time"

	"sova/internal/agent"
	"sova/internal/fsop"
)

// A CMS replaces its own files when it is updated, and those of its themes
// and extensions with theirs. Site Audit fixes must not go there: what an
// update keeps (a child theme, a small plugin, an override) is offered to
// the model instead, and a theme's own file is changed only with a warning.

type fixCMS struct {
	name string // wordpress joomla drupal opencart prestashop
	root string // its folder inside the site's folder, "." for the same one
}

const (
	riskCore      = "core"
	riskExtension = "extension"
	riskTheme     = "theme"
)

// A file only this CMS has.
var fixCMSMarks = []struct{ name, file string }{
	{"wordpress", "wp-includes/version.php"},
	{"joomla", "administrator/manifests/files/joomla.xml"},
	{"drupal", "core/lib/Drupal.php"},
	{"prestashop", "classes/PrestaShopAutoload.php"},
	{"opencart", "catalog/controller/common/header.php"},
}

func (s *Server) detectFixCMS(ctx context.Context, j *fixJob, roots ...string) *fixCMS {
	for i, root := range roots {
		if i > 0 && root == roots[0] {
			continue
		}
		for _, m := range fixCMSMarks {
			var st fsop.Entry
			if j.fs(ctx, s, fsop.Op{Op: "stat", Path: path.Join(root, m.file)}, &st) == nil {
				return &fixCMS{m.name, root}
			}
		}
	}
	return nil
}

func hasDir(p string, dirs ...string) bool {
	for _, d := range dirs {
		if strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// risk tells what an update of the CMS does with a file: riskCore and
// riskExtension files are replaced, riskTheme ones when the theme has
// updates; "" is the site's own. unit is the theme's or extension's folder.
func (c *fixCMS) risk(p string) (kind, unit string) {
	if c.root != "." {
		rest, ok := strings.CutPrefix(p, c.root+"/")
		if !ok {
			return "", ""
		}
		p = rest
	}
	part := strings.Split(p, "/")
	top := func(n int) string { return path.Join(c.root, strings.Join(part[:n], "/")) }
	rootPHP := len(part) == 1 && strings.HasSuffix(strings.ToLower(p), ".php")
	switch c.name {
	case "wordpress":
		switch {
		case hasDir(p, "wp-content/themes") && len(part) > 3:
			return riskTheme, top(3)
		case hasDir(p, "wp-content/plugins"):
			return riskExtension, top(3)
		case hasDir(p, "wp-admin", "wp-includes"), rootPHP:
			return riskCore, ""
		}
	case "joomla":
		switch {
		case hasDir(p, "templates") && len(part) > 3 && part[2] == "html":
			return "", "" // overrides
		case hasDir(p, "templates") && len(part) > 2:
			return riskTheme, top(2)
		case hasDir(p, "plugins") && len(part) > 3:
			return riskExtension, top(3)
		case hasDir(p, "components", "modules") && len(part) > 2:
			return riskExtension, top(2)
		case hasDir(p, "language/overrides"):
			return "", ""
		case hasDir(p, "administrator", "api", "cli", "includes", "language", "layouts", "libraries", "media", "plugins", "components", "modules"), rootPHP:
			return riskCore, ""
		}
	case "drupal":
		switch {
		case hasDir(p, "modules/custom", "themes/custom", "profiles/custom"):
			return "", ""
		case hasDir(p, "modules/contrib", "themes/contrib", "profiles/contrib") && len(part) > 3:
			return riskExtension, top(3)
		case hasDir(p, "core", "vendor"), rootPHP, p == "robots.txt":
			return riskCore, ""
		case hasDir(p, "themes") && len(part) > 2:
			return riskTheme, top(2)
		case hasDir(p, "modules") && len(part) > 2:
			return riskExtension, top(2)
		}
	case "prestashop":
		switch {
		case hasDir(p, "override"):
			return "", ""
		case hasDir(p, "themes") && len(part) > 2:
			return riskTheme, top(2)
		case hasDir(p, "modules") && len(part) > 2:
			return riskExtension, top(2)
		case hasDir(p, "classes", "controllers", "src", "app", "config", "js", "localization", "pdf", "tools", "vendor", "webservice"), strings.HasPrefix(p, "admin") && len(part) > 1, rootPHP:
			return riskCore, ""
		}
	case "opencart":
		switch {
		case strings.HasPrefix(p, "system/") && len(part) == 2 && strings.HasSuffix(p, ".ocmod.xml"):
			return "", ""
		case hasDir(p, "catalog/view/theme") && len(part) > 4:
			return riskTheme, top(4)
		case hasDir(p, "extension") && len(part) > 2:
			return riskExtension, top(2)
		case hasDir(p, "admin", "catalog", "system", "install"), rootPHP:
			return riskCore, ""
		}
	}
	return "", ""
}

var (
	wpChildRe    = regexp.MustCompile(`(?im)^[\s*#@/]*Template:\s*\S`)
	prestaParent = regexp.MustCompile(`(?m)^parent:\s*\S`)
)

// ownTheme: a child theme is the site's own, updates go to its parent.
func (s *Server) ownTheme(ctx context.Context, j *fixJob, unit string) bool {
	mark, re := "", wpChildRe
	switch j.cms.name {
	case "wordpress":
		mark = unit + "/style.css"
	case "prestashop":
		mark, re = unit+"/config/theme.yml", prestaParent
	default:
		return false
	}
	j.mu.Lock()
	f := j.files[mark]
	j.mu.Unlock()
	if f != nil {
		return re.MatchString(f.After)
	}
	var out struct{ Content string }
	return j.fs(ctx, s, fsop.Op{Op: "read", Path: mark}, &out) == nil && re.MatchString(out.Content)
}

// guardCMS looks at a file about to be changed. refusal is told to the
// model; risk is shown to the person with the change.
func (s *Server) guardCMS(ctx context.Context, j *fixJob, p string) (risk, refusal string) {
	if j.cms == nil {
		return "", ""
	}
	kind, unit := j.cms.risk(p)
	if kind == "" {
		return "", ""
	}
	if unit != "" {
		// A folder this fix makes is a new plugin or theme of the site's own.
		j.mu.Lock()
		made := j.made[unit]
		j.mu.Unlock()
		if made {
			return "", ""
		}
		var st fsop.Entry
		if err := j.fs(ctx, s, fsop.Op{Op: "stat", Path: unit}, &st); err != nil && strings.Contains(err.Error(), "no such file") {
			j.mu.Lock()
			if j.made == nil {
				j.made = map[string]bool{}
			}
			j.made[unit] = true
			j.mu.Unlock()
			return "", ""
		}
	}
	if kind == riskTheme {
		if s.ownTheme(ctx, j, unit) {
			return "", ""
		}
		return riskTheme, ""
	}
	what := "belongs to the CMS itself"
	if kind == riskExtension {
		what = "belongs to an installed extension"
	}
	return "", "Not changed: this file " + what + ", and its next update would overwrite the edit. " + fixCMSGuide[j.cms.name]
}

// Where a change survives updates, and what the owner has to do for it.
var fixCMSGuide = map[string]string{
	"wordpress":  `WordPress: core and plugin files are closed. Choose in this order: 1) the active child theme, if there is one; 2) a small must-use plugin, one new file wp-content/mu-plugins/sova-fixes.php, which works at once without activation: use hooks such as wp_head, document_title_parts, wp_robots, the_content or template_redirect, start it with the plugin header and an ABSPATH check, prefix function names with sova_fix_; 3) only when markup of a template must change, a child theme: wp-content/themes/PARENT-child/style.css with "Theme Name:" and "Template: PARENT", functions.php that loads the parent's style, and a copy of only the changed template. A new child theme does nothing until the owner activates it in Appearance → Themes, and the Customizer settings and menus of the parent have to be checked after that: say so in the summary. If an SEO plugin (Yoast, Rank Math, All in One SEO, SEOPress) is in wp-content/plugins, it prints titles, descriptions and canonical links itself: do not add a second one, use its filters or tell the owner which setting to change. Which theme is active is kept in the database: judge by the pages' markup, and say what you assumed.`,
	"joomla":     `Joomla: core, components, modules and plugins are closed. Use a template override: copy the layout into templates/TEMPLATE/html/ (components: html/com_NAME/VIEW/, modules: html/mod_NAME/, layouts: html/layouts/) and change the copy; updates keep that folder. For other output make a small new system plugin plugins/system/sovafixes with its manifest XML; the owner has to find it in System → Install → Discover and enable it: say so in the summary. The template's own index.php is overwritten by the template's update. Titles, descriptions and robots of articles and menu items are kept in the database: tell the owner which field to fill in.`,
	"drupal":     `Drupal: core, vendor and contributed projects are closed, and robots.txt and index.php are written again by Composer. Make a small module in modules/custom/sova_fixes with hooks (page_attachments, preprocess_html), or change a theme in themes/custom; a sub-theme there overrides templates of its base theme. A .yml file (sova_fixes.info.yml) cannot be created here: if the module does not exist yet, give its content to the owner in the summary. The owner enables the module and clears the cache: say so.`,
	"opencart":   `OpenCart: core and extension files are closed. Make an OCMOD file system/sova_fixes.ocmod.xml (modification, name, code, version, author, then file path= with operation, search and add): the owner has to refresh it in Extensions → Modifications: say so in the summary. OpenCart 4.0 has no OCMOD: there describe the change instead. Templates of the shop's own theme in catalog/view/theme/NAME may be changed; the default one is overwritten by updates. Meta titles and descriptions of products and categories are kept in the database: tell the owner which field to fill in.`,
	"prestashop": `PrestaShop: core and modules are closed. Classes and controllers are changed by files in override/; output of modules by copies of their templates in themes/THEME/modules/NAME/. classic and hummingbird are overwritten by updates: change a child theme if there is one, else warn the owner. The owner clears the cache in Advanced Parameters → Performance: say so in the summary. Meta titles and descriptions are kept in the database: tell the owner which field to fill in.`,
}

var fixCMSTitle = map[string]string{"wordpress": "WordPress", "joomla": "Joomla", "drupal": "Drupal", "opencart": "OpenCart", "prestashop": "PrestaShop"}

func (c *fixCMS) brief() string {
	where := ""
	if c.root != "." {
		where = " in " + c.root + " (paths below are inside it)"
	}
	return "\n\nThe site runs " + fixCMSTitle[c.name] + where + ". It can be updated, by itself too, and an update replaces its own files, so a change must be put where updates keep it. " +
		fixCMSGuide[c.name] + " Editing a theme's own files is possible only as the last resort: the owner is then warned that the theme's update will overwrite the edit; name those files in the summary. Always tell the owner in the summary what they have to do for the changes to work.\n"
}

// lintFix gives the first PHP file the fix would break: a broken plugin or
// template takes the whole site down. A file broken before is not judged.
func (s *Server) lintFix(ctx context.Context, owner, php string, files []*fixFile) (file, problem string) {
	if php == "" {
		return "", ""
	}
	check := func(text string) string {
		var out struct{ Error string }
		if s.agent.CallTimeout(ctx, time.Minute, "php.lint", agent.PHPLintParams{Owner: owner, PHP: php, Content: text}, &out) != nil {
			return ""
		}
		return out.Error
	}
	for _, f := range files {
		if e := strings.ToLower(path.Ext(f.Path)); e != ".php" && e != ".phtml" && e != ".inc" {
			continue
		}
		if msg := check(f.After); msg != "" && (f.Created || check(f.Before) == "") {
			return f.Path, msg
		}
	}
	return "", ""
}

// childStyle: a child theme begins with its style.css, the one style sheet a
// fix may write.
func (j *fixJob) childStyle(p string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.cms != nil && j.cms.name == "wordpress" && path.Base(p) == "style.css" && j.made[path.Dir(p)]
}

// staged marks a change an update will overwrite, for the person and for the
// model.
func (j *fixJob) staged(p, risk string) func(string, bool) (string, bool) {
	return func(text string, failed bool) (string, bool) {
		if failed || risk == "" {
			return text, failed
		}
		j.mu.Lock()
		if f := j.files[p]; f != nil {
			f.Risk = risk
		}
		j.mu.Unlock()
		return text + " An update of this theme will overwrite it: use a place that updates keep if there is one, and name this file in the summary.", false
	}
}
