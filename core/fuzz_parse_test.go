package core

import "testing"

// feed junk to every Parse* across cores to ensure no panic.
func TestParseNoPanicOnJunk(t *testing.T) {
	inputs := [][]byte{
		nil, []byte(""), []byte("{"), []byte("null"), []byte("[]"),
		[]byte(`{"a":1}`), []byte(`{"data":null}`), []byte(`{"data":{"accounts":"x"}}`),
		[]byte(`{"code":0,"data":{"response":{"data":{"accounts":[{"PackageName":1}]}}}}`),
		[]byte(`{"tasks":"notarray","progress":[]}`),
		[]byte(`{"state":123,"record_id":"str"}`),
		[]byte(`{"credentials":"x"}`),
	}
	cores := []Provider{ProviderWBIntl, ProviderWBCN, ProviderCodeArts}
	for _, p := range cores {
		c := Dispatch(p)
		if c == nil {
			t.Fatalf("dispatch nil %s", p)
		}
		for _, in := range inputs {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("PANIC provider=%s input=%q: %v", p, string(in), r)
					}
				}()
				_, _ = c.ParseCredential(in)
				_, _ = c.ParseCredits(in)
				_, _ = c.ParseAccountInfo(in)
				_, _ = c.ParseModels(in)
			}()
		}
	}
}
