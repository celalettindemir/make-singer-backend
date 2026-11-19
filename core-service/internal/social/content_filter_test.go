package social

import (
	"context"
	"errors"
	"testing"
)

func wantContentField(t *testing.T, err error, field string) {
	t.Helper()
	var ce *ContentError
	if !errors.As(err, &ce) || ce.Field != field {
		t.Fatalf("err = %v, want ContentError{%s}", err, field)
	}
	if errors.Is(err, ErrValidation) {
		t.Fatal("ContentError must not match ErrValidation")
	}
}

func TestSaveProfile_OffensiveFields(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		field string
		input ProfileInput
	}{
		{"kullaniciAdi", ProfileInput{Username: "siktir_42", DisplayName: "Ali"}},
		{"gorunenAd", ProfileInput{Username: "ali", DisplayName: "Orospu Çocuğu"}},
		{"bio", ProfileInput{Username: "ali", DisplayName: "Ali", Bio: "fuck you all"}},
	}
	for _, c := range cases {
		s, _ := newTestService(storeWithProfile())
		_, err := s.SaveProfile(ctx, userA, c.input)
		wantContentField(t, err, c.field)
	}
	s, _ := newTestService(storeWithProfile())
	if _, err := s.SaveProfile(ctx, userA, ProfileInput{Username: "sikke.ci", DisplayName: "Şikâyet"}); err != nil {
		t.Fatalf("innocent profile rejected: %v", err)
	}
}

func TestCreatePublication_Offensive(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(storeWithProfile())
	req := validRequest()
	req.Title = "siktir git"
	_, err := s.CreatePublication(ctx, userA, req)
	wantContentField(t, err, "baslik")
	req = validRequest()
	req.Description = "what the fuck"
	_, err = s.CreatePublication(ctx, userA, req)
	wantContentField(t, err, "aciklama")
}

func TestUpdatePublication_Offensive(t *testing.T) {
	store := newFakeStore()
	store.publications[pubX] = fakePublication(pubX, userA, VisibilityEveryone, StatusPublished)
	s, _ := newTestService(store)
	desc := "orospu"
	_, err := s.UpdatePublication(context.Background(), userA, pubX, PublicationPatch{Description: &desc})
	wantContentField(t, err, "aciklama")
}

func TestPostComment_Offensive(t *testing.T) {
	s, _ := newTestService(commentStore())
	_, err := s.PostComment(context.Background(), userA, pubX, CommentInput{Text: "s1ktir"})
	wantContentField(t, err, "metin")
}

func TestSuspendedCheckComesBeforeFilter(t *testing.T) {
	s, _ := newTestService(suspendedStore())
	_, err := s.PostComment(context.Background(), userA, pubY, CommentInput{Text: "siktir"})
	if !errors.Is(err, ErrSuspended) {
		t.Fatalf("err = %v, want ErrSuspended", err)
	}
}
