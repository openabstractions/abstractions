package product

import (
	"reflect"
	"testing"
)

// ProviderComponents copies every field of each row, and a change to the
// copy leaves the table as it was. Each field of the row under test is
// filled by reflection, so a field added later is covered too.
func TestProviderComponentsCopiesEveryField(t *testing.T) {
	var row ProviderComponent
	v := reflect.ValueOf(&row).Elem()
	for i := range v.NumField() {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString(v.Type().Field(i).Name)
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{v.Type().Field(i).Name}))
		case reflect.Map:
			f.Set(reflect.ValueOf(map[string][]string{v.Type().Field(i).Name: {"program"}}))
		default:
			t.Fatalf("field %s of kind %s has no filler in this test", v.Type().Field(i).Name, f.Kind())
		}
	}
	saved := providerComponents
	providerComponents = []ProviderComponent{row}
	t.Cleanup(func() { providerComponents = saved })
	got := ProviderComponents()
	if len(got) != 1 || !reflect.DeepEqual(got[0], row) {
		t.Fatalf("copy %+v, want %+v", got, row)
	}
	got[0].Names[0], got[0].InstanceNames[0], got[0].Declarers["Declarers"][0] = "changed", "changed", "changed"
	if kept := providerComponents[0]; kept.Names[0] != "Names" || kept.InstanceNames[0] != "InstanceNames" || kept.Declarers["Declarers"][0] != "program" {
		t.Fatalf("a change to the copy reached the table: %+v", kept)
	}
}
