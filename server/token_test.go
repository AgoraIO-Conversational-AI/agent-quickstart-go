package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

// tokenServices maps AccessToken2 service type to account (RTC = 1, RTM = 2, ConvoAI = 9).
func tokenServices(t *testing.T, token string) map[uint16]string {
	t.Helper()
	if !strings.HasPrefix(token, "007") {
		t.Fatalf("expected an AccessToken2 token, got %q", token)
	}
	compressed, err := base64.StdEncoding.DecodeString(token[3:])
	if err != nil {
		t.Fatalf("decode token: %v", err)
	}
	reader, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("inflate token: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("inflate token: %v", err)
	}
	offset := 0
	u16 := func() uint16 {
		value := binary.LittleEndian.Uint16(data[offset:])
		offset += 2
		return value
	}
	raw := func() []byte {
		size := int(u16())
		offset += size
		return data[offset-size : offset]
	}
	raw()        // signature
	raw()        // app ID
	offset += 12 // issued, expiry, salt
	services := map[uint16]string{}
	for count := u16(); count > 0; count-- {
		serviceType := u16()
		offset += 6 * int(u16()) // uint16 key + uint32 expiry per privilege
		if serviceType == 1 {
			raw() // channel
		}
		account := ""
		if serviceType == 1 || serviceType == 2 {
			account = string(raw())
		}
		services[serviceType] = account
	}
	return services
}

func TestGenerateConfigTokenIsRTCAndRTMOnly(t *testing.T) {
	service := &agentService{
		appID:       "0123456789abcdef0123456789abcdef",
		certificate: "fedcba9876543210fedcba9876543210",
	}
	config, err := service.generateConfig("room", 4321)
	if err != nil {
		t.Fatalf("generateConfig returned error: %v", err)
	}
	got := tokenServices(t, config.Token)
	// The client token must not carry the ConvoAI service (9), which authenticates REST calls.
	if len(got) != 2 || got[1] != "4321" || got[2] != "4321" {
		t.Fatalf("expected RTC and RTM services for 4321 only, got %v", got)
	}
}
