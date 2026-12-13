// kkm-agent runs on the clinic PC alongside KKMServer. Only outbound HTTPS
// is required. Never retry a RegisterCheck HTTP request, even on timeout.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"

	"vetapp-backend/internal/fiscal"
)

type agent struct {
	client                            *http.Client
	api, local, token, user, password string
}

func (a agent) post(remote bool, data, out any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	endpoint := a.local
	if remote {
		endpoint = a.api
	}
	req, err := http.NewRequest("POST", endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if remote {
		req.Header.Set("Authorization", "Bearer "+a.token)
	} else if a.user != "" {
		req.SetBasicAuth(a.user, a.password)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (a agent) health(device fiscal.Device) (fiscal.Health, error) {
	var r struct {
		Status *int
		Error  string
		Info   struct {
			KktNumber, InnOrganization, FnNumber string
			SessionState                         int
			Fiscal                               bool `json:"FN_IsFiscal"`
		}
	}
	if err := a.post(false, map[string]string{"Command": "GetDataKKT", "KktNumber": device.Serial, "InnKkm": device.INN}, &r); err != nil {
		return fiscal.Health{}, err
	}
	if r.Status == nil || *r.Status != 0 || r.Error != "" || !r.Info.Fiscal || r.Info.KktNumber != device.Serial || r.Info.InnOrganization != device.INN || r.Info.FnNumber == "" {
		return fiscal.Health{}, errors.New("check device, fiscal drive and organization")
	}
	return fiscal.Health{Device: device, FnNumber: r.Info.FnNumber, SessionState: r.Info.SessionState}, nil
}

func (a agent) runTask(task fiscal.Task) (*fiscal.Result, error) {
	var request any
	switch task.Command {
	case "RegisterCheck":
		if task.Sale == nil || task.Sale.Device != task.Device || task.Sale.IdCommand != task.IdCommand ||
			task.Sale.Command != task.Command || task.Sale.PayByProcessing || (task.Sale.TypeCheck != 0 && task.Sale.TypeCheck != 1) || !task.Sale.IsFiscalCheck {
			return nil, errors.New("invalid receipt task")
		}
		request = task.Sale
	case "OpenShift", "CloseShift":
		if task.Shift == nil || task.Shift.Device != task.Device || task.Shift.Command != task.Command || task.Shift.IdCommand != task.IdCommand {
			return nil, errors.New("invalid shift task")
		}
		request = task.Shift
	case "GetRezult":
		request = map[string]string{"Command": task.Command, "IdCommand": task.IdCommand}
	default:
		return nil, nil
	}
	var result fiscal.Result
	if err := a.post(false, request, &result); err != nil {
		return nil, err
	}
	if task.Shift != nil {
		// The next GetDataKKT state confirms a shift transition.
		return nil, nil
	}
	if result.IdCommand != task.IdCommand {
		// An unknown response cannot serve as proof. Ask the server to flag it.
		return &fiscal.Result{IdCommand: task.IdCommand}, errors.New("unmatched command")
	}
	return &result, nil
}

func main() {
	base, err := url.Parse(os.Getenv("VETAPP_API"))
	token := os.Getenv("VETAPP_AGENT_TOKEN")
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || len(token) < 32 {
		log.Fatal("set VETAPP_API (HTTPS origin) and VETAPP_AGENT_TOKEN")
	}
	a := agent{api: base.JoinPath("api/fiscal/poll").String(), token: token, local: "http://127.0.0.1:5893/Execute",
		user: os.Getenv("KKM_USER"), password: os.Getenv("KKM_PASSWORD"),
		client: &http.Client{Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	poll := fiscal.Poll{Refunds: true}
	for {
		var task fiscal.Task
		if err := a.post(true, poll, &task); err != nil {
			// Never present stale hardware status after losing the upstream link.
			poll.Health = fiscal.Health{}
			log.Printf("VetApp poll failed: %v", err)
			time.Sleep(5 * time.Second)
			continue
		}
		if task.Command != "GetDataKKT" {
			poll.Result, err = a.runTask(task)
		}
		if err != nil {
			log.Printf("KKM result unavailable: %v", err)
		}
		if poll.Result == nil {
			time.Sleep(3 * time.Second)
		} else {
			time.Sleep(time.Second)
		}
		poll.Health, err = a.health(task.Device)
		if err != nil {
			log.Printf("KKM health failed: %v", err)
		}
	}
}
