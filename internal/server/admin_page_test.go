package server

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestKeyEditorControlsStayInsideDrawer(t *testing.T) {
	document, err := html.Parse(strings.NewReader(adminPageNew))
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]*html.Node)
	for node := range document.Descendants() {
		for _, attr := range node.Attr {
			if attr.Key == "id" {
				byID[attr.Val] = node
			}
		}
	}
	assertInside := func(childID, parentID string) {
		t.Helper()
		if child := byID[childID]; child != nil {
			for ancestor := range child.Ancestors() {
				if ancestor == byID[parentID] {
					return
				}
			}
		}
		t.Errorf("#%s must be inside #%s", childID, parentID)
	}
	assertInside("keyForm", "drawerShade")
	for _, control := range []string{"changeSecret", "upstreamKey", "weight", "enabled", "changeProxy", "proxyFields", "saveButton"} {
		assertInside(control, "keyForm")
	}
}
