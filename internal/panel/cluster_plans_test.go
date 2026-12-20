package panel

import (
	"strconv"
	"strings"
	"testing"
)

func catalogPlan(key, name string, adopt int, price int) string {
	a := ""
	if adopt > 0 {
		a = `,"adopt":` + strconv.Itoa(adopt)
	}
	return `{"key":"` + key + `","name":"` + name + `","sites":3,"disk_mb":1024,"ssh":"sftp","price":` + strconv.Itoa(price) +
		`,"ai":false,"wordpress":true,"analytics":false,"speed":false,"diskanalyzer":false,"cloudflare":false,"replay":false,"docker_apps":0,"docker_memory_mb":0,"traffic_gb":0` + a + `}`
}

func TestClusterCatalogTouchesOnlyItsPlans(t *testing.T) {
	s, _ := twoClients(t)
	h := clusterNode(t, s)
	const key = "sova_cluster.test"
	s.must(t, `INSERT INTO hosting_plans(id,name,sites,price) VALUES(50,'Local',1,100),(51,'Mine',2,200)`)
	s.must(t, `UPDATE users SET plan_id=51 WHERE id=7`)
	// An empty push changes nothing.
	clusterCall(t, h, key, "cluster/catalog", `{"plans":[],"remove":[]}`, 200)
	// A new plan; another whose name a local plan has is refused, not merged.
	out := clusterCall(t, h, key, "cluster/catalog", `{"plans":[`+catalogPlan("aaaaaaaaaaaaaaaa", "Cluster", 0, 500)+`,`+catalogPlan("bbbbbbbbbbbbbbbb", "Local", 0, 500)+`]}`, 200)
	if !strings.Contains(out, `"aaaaaaaaaaaaaaaa":"ok"`) || !strings.Contains(out, `"bbbbbbbbbbbbbbbb":"plan_name_taken"`) {
		t.Fatal(out)
	}
	var price int
	var cluster any
	s.db.QueryRow("SELECT price,cluster FROM hosting_plans WHERE id=50").Scan(&price, &cluster)
	if price != 100 || cluster != nil {
		t.Fatal("local plan touched", price, cluster)
	}
	// Taken over by name only when the controller names it.
	out = clusterCall(t, h, key, "cluster/catalog", `{"plans":[`+catalogPlan("cccccccccccccccc", "Mine 2", 51, 700)+`]}`, 200)
	if !strings.Contains(out, `"cccccccccccccccc":"ok"`) {
		t.Fatal(out)
	}
	var name string
	s.db.QueryRow("SELECT name,price FROM hosting_plans WHERE id=51 AND cluster='cccccccccccccccc'").Scan(&name, &price)
	if name != "Mine 2" || price != 700 {
		t.Fatal(name, price)
	}
	// Kept plans are read-only for the panel and the old cluster route.
	admin := signedIn(t, s, h, 1)
	admin.want(409, "PUT", "/plans/51", `{"name":"x"}`)
	admin.want(409, "DELETE", "/plans/51", "")
	clusterCall(t, h, key, "cluster/plans/51", `{"name":"x"}`, 409)
	// Status shows the key.
	if st := clusterCall(t, h, key, "cluster/status", "", 200); !strings.Contains(st, `"cluster":"cccccccccccccccc"`) || !strings.Contains(st, `"catalog":true`) {
		t.Fatal(st)
	}
	// Removal: used plan stays as this server's own, unused one goes.
	out = clusterCall(t, h, key, "cluster/catalog", `{"plans":[],"remove":["aaaaaaaaaaaaaaaa","cccccccccccccccc"]}`, 200)
	if !strings.Contains(out, `"aaaaaaaaaaaaaaaa":"deleted"`) || !strings.Contains(out, `"cccccccccccccccc":"kept"`) {
		t.Fatal(out)
	}
	admin.want(200, "PUT", "/plans/51", `{"name":"Mine 3","ssh":"sftp"}`)
	// Unlink.
	clusterCall(t, h, key, "cluster/catalog", `{"plans":[`+catalogPlan("dddddddddddddddd", "D", 0, 1)+`]}`, 200)
	var id int
	s.db.QueryRow("SELECT id FROM hosting_plans WHERE cluster='dddddddddddddddd'").Scan(&id)
	admin.want(200, "POST", "/plans/"+strconv.Itoa(id)+"/unlink", "")
	admin.want(200, "PUT", "/plans/"+strconv.Itoa(id), `{"name":"D","ssh":"sftp"}`)
	// The Cluster module is never put on a node.
	clusterCall(t, h, key, "cluster/modules/cluster", "{}", 403)
}
