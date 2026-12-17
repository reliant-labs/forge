package dbmask

import (
	"strconv"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/schemadef"
)

func TestReferenceMaskingCompatibility(t *testing.T) {
	for _, marker := range []string{"forge:secret", "forge:pii=name", "forge:pii=email", "forge:pii=text"} {
		t.Run(marker, func(t *testing.T) {
			s := shopSchema()
			s.Tables[0].Columns[1].Comment = ""
			s.Tables[1].Columns[1].Comment = marker
			if _, err := NewPlan(s, Policy{}); err == nil || !strings.Contains(err.Error(), "private values must not be copied") {
				t.Fatalf("private FK to kept key accepted: %v", err)
			}
		})
	}
	for _, strategy := range []string{"name", "text", "address", "email"} {
		s := shopSchema()
		s.Tables[0].Columns[1].Comment = "forge:pii=" + strategy
		plan := mustPlan(t, s, Policy{})
		parent := planned(t, plan, "users", "email")
		child := planned(t, plan, "orders", "user_email")
		if parent.field() != child.field() || !child.Unique {
			t.Fatalf("different reference formatting: %+v vs %+v", parent, child)
		}
		s.Tables[0].Columns[1].MaxChars = 30
		s.Tables[1].Columns[1].MaxChars = 20
		if _, err := NewPlan(s, Policy{}); err == nil || !strings.Contains(err.Error(), "incompatible masking") {
			t.Fatalf("incompatible caps accepted: %v", err)
		}
	}
}

func TestDeclaredIntegerMasking(t *testing.T) {
	m, err := NewMasker([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		decl, base string
		bits       int
	}{{"SMALLINT", "int2", 16}, {"INTEGER", "int4", 32}, {"BIGINT", "int8", 64}} {
		s := Schema{Tables: []schemadef.Table{{Schema: "public", Name: "numbers", Columns: []schemadef.Column{col("value", tc.decl, notNull, comment("forge:secret"))}}}}
		c := planned(t, mustPlan(t, s, Policy{}), "numbers", "value")
		if c.Type.Name != tc.base {
			t.Fatalf("%s: %+v", tc.decl, c.Type)
		}
		for _, v := range []string{"1", "42", "30000"} {
			masked, err := maskValue(m, c, v)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := strconv.ParseInt(masked, 10, tc.bits); err != nil {
				t.Fatalf("%s out of range: %s: %v", tc.decl, masked, err)
			}
		}
	}
}

func TestMaskNumericArrayLosslessly(t *testing.T) {
	m, err := NewMasker([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	c := ColumnPlan{Strategy: StrategyHash, Type: ColumnType{Class: ClassInt, Name: "int8", Array: true}}
	got, err := maskValue(m, c, `[[9007199254740993,null],[9007199254740992,42]]`)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := m.Mask(StrategyHash, Field{Type: ColumnType{Class: ClassInt, Name: "int8"}}, "9007199254740993")
	b, _ := m.Mask(StrategyHash, Field{Type: ColumnType{Class: ClassInt, Name: "int8"}}, "9007199254740992")
	if a == b || !strings.Contains(got, `"`+a+`",NULL`) || !strings.Contains(got, `"`+b+`"`) {
		t.Fatalf("lost precision or failed to mask: %s", got)
	}
}
