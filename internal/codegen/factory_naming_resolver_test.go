package codegen

import "testing"

func TestResolveRequestFactoryName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		taken map[string]bool
		want  string
	}{
		{"free keeps the historical name", nil, "NewCreateWidgetRequest"},
		{"occupied by a type", map[string]bool{"NewCreateWidgetRequest": true}, "ForgeNewCreateWidgetRequest"},
		{"its helper constant is occupied", map[string]bool{"createWidgetRequestParentSQL": true}, "ForgeNewCreateWidgetRequest"},
		{"the fallback is occupied too", map[string]bool{"NewCreateWidgetRequest": true, "ForgeNewCreateWidgetRequest": true}, "ForgeNewCreateWidgetRequest2"},
		{"and its numbered fallback", map[string]bool{"NewCreateWidgetRequest": true, "ForgeNewCreateWidgetRequest": true, "ForgeNewCreateWidgetRequest2": true}, "ForgeNewCreateWidgetRequest3"},
	} {
		if got := resolveRequestFactoryName("NewCreateWidgetRequest", tc.taken); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}
