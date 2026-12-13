package handlers

import "testing"

func TestWeakPin(t *testing.T) {
	cases := map[string]bool{
		"0000": true, "7777": true, // one digit
		"1234": true, "6789": true, "4321": true, "9876": true, // runs
		"123": true, "12345": true, "12a4": true, "": true, "１２３４": true, // not 4 ASCII digits
		"1357": false, "2580": false, "1123": false, "9081": false, "0912": false,
	}
	for pin, want := range cases {
		if got := weakPin(pin); got != want {
			t.Errorf("weakPin(%q) = %v, want %v", pin, got, want)
		}
	}
}

func TestDeviceHashIsStableAndDistinct(t *testing.T) {
	if string(deviceHash("a")) != string(deviceHash("a")) {
		t.Fatal("hash must be deterministic")
	}
	if string(deviceHash("a")) == string(deviceHash("b")) {
		t.Fatal("different tokens must hash differently")
	}
}
