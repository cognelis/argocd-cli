package commands

import "testing"

func TestWaitNeedsEveryPositiveResourceSelector(t *testing.T) {
	var app applicationRow
	api := appSelection{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}
	worker := api
	worker.Name = "worker"
	wait := appWaitConditions{sync: true}
	if wait.ready(app, []appSelection{api}) {
		t.Fatal("missing deployment passed")
	}
	app.Status.Resources = []appResourceStatus{{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api", Status: "Synced"}}
	if !wait.ready(app, []appSelection{api}) || wait.ready(app, []appSelection{api, worker}) {
		t.Fatal("wait did not distinguish partial resource matches")
	}
	worker.Exclude = true
	if !wait.ready(app, []appSelection{api, worker}) {
		t.Fatal("an exclusion required a match")
	}
}
