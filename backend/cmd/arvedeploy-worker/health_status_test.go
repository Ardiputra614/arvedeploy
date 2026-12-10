package main

import (
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestHealthStatusOK(t *testing.T) {
	root := &models.Project{HealthCheckPath: "/", HealthCheckStatus: 200}
	for _, s := range []int{200, 301, 404} {
		if err := healthStatusOK(root, s); err != nil {
			t.Fatalf("/ with %d: %v", s, err)
		}
	}
	if healthStatusOK(root, 502) == nil {
		t.Fatal("/ accepted 502")
	}
	strict := &models.Project{HealthCheckPath: "/api/v1/health", HealthCheckStatus: 200}
	if healthStatusOK(strict, 204) != nil || healthStatusOK(strict, 404) == nil || healthStatusOK(strict, 500) == nil {
		t.Fatal("strict path rules wrong")
	}
	custom := &models.Project{HealthCheckPath: "/x", HealthCheckStatus: 418}
	if healthStatusOK(custom, 418) != nil || healthStatusOK(custom, 200) == nil {
		t.Fatal("custom status rules wrong")
	}
}
