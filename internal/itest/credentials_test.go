package itest

import (
	"fmt"
	"testing"
	"vetapp-backend/internal/models"
)

func TestCredentialsPublishedOnlyByConsent(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "abc@test.invalid", "phone": "5", "personal": "private", "bio": "vet bio", "public": true}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	lab := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 116, SK: clinicA, VetName: fmt.Sprint(vetA2), Phone: "0", Date: "2026-09-24"})
	path := fmt.Sprintf("/api/staff/credentials/%d", vetA2)
	mobile := fmt.Sprintf("/api/owner/pets/%d/procedures/%d/specialist", petA, lab.ID)
	expect(t, upload(t, vetB, path), 403)
	expect(t, upload(t, vetA2, path), 201)
	var docs []struct {
		ID      uint
		Visible bool
	}
	call(t, vetA, "GET", path, nil).json(t, &docs)
	if len(docs) != 1 || docs[0].Visible {
		t.Fatal("must default to private")
	}
	id := fmt.Sprintf("/%d", docs[0].ID)
	expect(t, call(t, owner, "GET", mobile+id, nil), 404)
	expect(t, call(t, vetA2, "PUT", path+id, map[string]bool{"visible": true}), 200)
	var profile map[string]any
	call(t, owner, "GET", mobile, nil).json(t, &profile)
	if len(profile) != 3 || profile["bio"] != "vet bio" {
		t.Fatal("invalid public profile")
	}
	expect(t, call(t, owner, "GET", mobile+id, nil), 200)
	expect(t, call(t, vetA, "DELETE", path+id, nil), 200)
	expect(t, call(t, owner, "GET", mobile+id, nil), 404)
}
