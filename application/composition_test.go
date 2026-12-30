package application

import (
	"strings"
	"testing"

	"core/api/routes"
	webhooksvc "core/services/webhook"
	"core/workers/supervisor"
)

func TestCompositionRootRequiresRuntimeDependencies(t *testing.T) {
	root, err := NewCompositionRoot(
		&App{Router: &routes.Router{}},
		webhooksvc.NewNotifier(),
		supervisor.New(supervisor.Options{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if root.App == nil || root.WebhookNotifier == nil || root.WorkerSupervisor == nil {
		t.Fatalf("composition root missing dependency: %#v", root)
	}
}

func TestCompositionRootRejectsMissingDependency(t *testing.T) {
	_, err := NewCompositionRoot(&App{Router: &routes.Router{}}, nil, supervisor.New(supervisor.Options{}))
	if err == nil || !strings.Contains(err.Error(), "webhook notifier") {
		t.Fatalf("err = %v, want webhook notifier validation", err)
	}
}
