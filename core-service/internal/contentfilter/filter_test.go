package contentfilter

import (
	"sync"
	"testing"
)

func TestFilter_TurkishCaseAndInnocentWords(t *testing.T) {
	f := Default()
	for _, text := range []string{"SİKTİR", "s1ktir", "siiiiktir", "orospu çocuğu", "Orospunun", "fuck you", "putain"} {
		if !f.Offensive(text) {
			t.Errorf("%q should be rejected", text)
		}
	}
	for _, text := range []string{"Şikâyet ettim", "sikke koleksiyonu", "ambulans geldi", "amca", "classic", "Scunthorpe", "assistant", "sıkıntı", "pros and cons", "con", "jugs", "pon", "my pic", "bok", "Dick", ""} {
		if f.Offensive(text) {
			t.Errorf("%q should pass", text)
		}
	}
}

func TestFilter_Username(t *testing.T) {
	f := Default()
	if !f.OffensiveUsername("siktir_42") {
		t.Error("siktir_42 should be rejected")
	}
	if !f.OffensiveUsername("si_ktir") {
		t.Error("separator-split name should be rejected")
	}
	for _, name := range []string{"sikke.ci", "ambulansci"} {
		if f.OffensiveUsername(name) {
			t.Errorf("%q should pass", name)
		}
	}
}

func TestFilter_ListSize(t *testing.T) {
	if n := len(Default().words) + len(Default().prefixes); n < 40 {
		t.Fatalf("list too small: %d", n)
	}
}

func TestFilter_ConcurrentUse(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if !Default().Offensive("siktir") || Default().Offensive("merhaba") {
					t.Error("wrong result")
				}
			}
		}()
	}
	wg.Wait()
}
