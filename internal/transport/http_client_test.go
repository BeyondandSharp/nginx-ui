package transport

import "testing"

func TestNewHTTPClientWithoutProxy(t *testing.T) {
	client, err := NewHTTPClient(" ")
	if err != nil {
		t.Fatal(err)
	}
	if client == nil {
		t.Fatal("NewHTTPClient returned a nil client")
	}
}

func TestNewHTTPClientRejectsInvalidProxy(t *testing.T) {
	if _, err := NewHTTPClient("://bad"); err == nil {
		t.Fatal("NewHTTPClient should reject an invalid proxy URL")
	}
}
