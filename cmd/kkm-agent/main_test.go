package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"vetapp-backend/internal/fiscal"
)

func TestDeviceRoundTrip(t *testing.T) {
	device := fiscal.Device{Serial: "abc", INN: "1234567890"}
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/Execute" {
			t.Error("wrong KKM endpoint")
		}
		if user, pass, ok := r.BasicAuth(); !ok || user != "fixture" || pass != "test" {
			t.Error("wrong KKM authorization")
		}
		var command struct {
			Command, IdCommand, KktNumber, InnKkm string
			PayByProcessing                       bool
		}
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		calls = append(calls, command.Command)
		switch command.Command {
		case "GetDataKKT":
			io.WriteString(w, `{"Status":0,"Info":{"SessionState":2,"KktNumber":"abc","InnOrganization":"1234567890","FN_IsFiscal":true,"FnNumber":"9999078900002838"}}`)
		case "RegisterCheck":
			if command.KktNumber != device.Serial || command.InnKkm != device.INN || command.PayByProcessing {
				t.Error("unsafe request")
			}
			// The KKT accepted the document but the response was interrupted.
			io.WriteString(w, "{")
		case "GetRezult":
			if command.IdCommand != "once" {
				t.Error("lost command ID")
			}
			io.WriteString(w, `{"Status":0,"IdCommand":"once","Command":"RegisterCheck","CheckNumber":18,"Cash":10,"ElectronicPayment":2.5,"QRCode":"t=20261213T120000&s=12.50&fn=9999078900002838&i=18&fp=123456&n=1"}`)
		default:
			t.Error("unexpected command")
		}
	}))
	defer server.Close()
	a := agent{client: server.Client(), local: server.URL + "/Execute", user: "fixture", password: "test"}
	health, err := a.health(device)
	if err != nil || health.SessionState != 2 {
		t.Fatal(err)
	}
	if _, err = a.health(fiscal.Device{Serial: "other"}); err == nil {
		t.Fatal("accepted wrong register")
	}
	task := fiscal.Task{Device: device, Command: "RegisterCheck", IdCommand: "once", Sale: &fiscal.Receipt{Device: device, IsFiscalCheck: true, Command: "RegisterCheck", IdCommand: "once", Cash: "10.00", ElectronicPayment: "2.50"}}
	if _, err = a.runTask(task); err == nil {
		t.Fatal("accepted incomplete result")
	}
	task.Command = "GetRezult"
	task.Sale = nil
	result, err := a.runTask(task)
	if err != nil || len(calls) != 4 {
		t.Fatalf("unexpected calls %v %v", calls, err)
	}
	if _, _, ok := result.Proof("once", health.FnNumber, 1000, 250, false); !ok {
		t.Fatal("proof rejected")
	}
}
