package main

import "testing"

// Two files whose names differ only in capitalisation would overwrite each other on a case-insensitive
// filesystem (macOS, Windows), so a model holding them is refused wherever it is added.
func TestHasCaseCollision(t *testing.T) {
	if collide, msg := hasCaseCollision([]string{"TestModel.gguf", "testmodel.gguf"}); !collide || msg == "" {
		t.Fatalf("a collision was not found: %v %q", collide, msg)
	}
	if collide, _ := hasCaseCollision([]string{"TestModel-Q4.gguf", "TestModel-Q8.gguf"}); collide {
		t.Fatal("names that differ in more than case were called a collision")
	}
	if collide, _ := hasCaseCollision([]string{"TestModel.gguf"}); collide {
		t.Fatal("one file cannot collide with itself")
	}
	if collide, _ := hasCaseCollision(nil); collide {
		t.Fatal("no files: collision")
	}
}

// The refusal comes before anything is copied to a node: on a case-insensitive filesystem the two files
// would have overwritten each other by the time an error was returned, so the check must run first.
func TestEnsureModelOnNodeRefusesCaseCollisionBeforeCopying(t *testing.T) {
	c := chatController(t)
	_, want := hasCaseCollision([]string{"TestModel.gguf", "testmodel.gguf"})
	m := &ModelRec{Name: "collide", Storage: "controller", Status: "ready",
		Files: []ModelFile{{Path: "TestModel.gguf", Bytes: 10}, {Path: "testmodel.gguf", Bytes: 10}}}
	err := c.ensureModelOnNode(t.Context(), "nobody", m)
	if err == nil || err.Error() != want {
		t.Fatalf("ensureModelOnNode returned %v, want the collision refusal %q", err, want)
	}
}
