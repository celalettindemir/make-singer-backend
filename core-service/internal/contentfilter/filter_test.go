package contentfilter

import (
	"sync"
	"testing"
)

func TestFilter_TurkishCaseAndInnocentWords(t *testing.T) {
	f := Default()
	for _, text := range []string{"SİKTİR", "s1ktir", "siiiiktir", "SIKTIR", "SIKERIM", "SIKEYIM", "SIKTIRGIT", "orospu çocuğu", "Orospunun", "fuck you", "putain"} {
		if !f.Offensive(text) {
			t.Errorf("%q should be rejected", text)
		}
	}
	for _, text := range []string{"Şikâyet ettim", "sikke koleksiyonu", "ambulans geldi", "amca", "classic", "Scunthorpe", "assistant", "sıkıntı", "pros and cons", "con", "jugs", "pon", "my pic", "bok", "Dick", "",
		// F1/F2: Turkish dotless ı and cross-language false positives
		"Bu şarkıyı sık sık dinliyorum", "SIK SIK", "dişimi sıktım", "sıkış tıkış", "bir sıkım limon",
		"Amina", "ananı ara", "çocuk anasını arıyor", "guitar fingering", "snatch the win", "bareback", "Lolita",
		"fromage râpé", "ma chatte dort", "tapette à mouches"} {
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
	for _, name := range []string{"sikke.ci", "ambulansci", "amina", "amina.k", "sık.sık"} {
		if f.OffensiveUsername(name) {
			t.Errorf("%q should pass", name)
		}
	}
}

func TestFilter_ListSize(t *testing.T) {
	n := 0
	for _, l := range Default().lists {
		n += len(l.words) + len(l.prefixes)
	}
	if n < 40 {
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
