package core

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestHongguoLVArgusMatchesOracle(t *testing.T) {
	got := hongguoLVArgus(
		"aid=8662&app_name=novelread&device_id=718398322648363&iid=718398322652459&version_name=7.4.3.32&video_id=7690411695105133592",
		"", 1796361541, 8662, "718398322648363", "718398322652459", 305419896)
	want := "8oHu8LnZm0OtJJIaSr1427D+yeH70h5aZTVjoSW7MfFi/vh5zXL4ty16hQrmZEd443uGONo48Umml0PACtBfQ5rWoQfWXb2X6Kg/NovViNS/k2oTPLS+1X9a5FD8YvuGoyU+G2bs+4d+Z4pZoVemBSLr7MZ3cHnxKsqwJbyuxGlFPVmzUhMFLXiRUfjSN0le0eZumMpr8AgOyvzF47RAunXWrzebSFK0zuSkfXYwmKbxwx+MdB7m/tRtzxmD0ljePn2PW9sI2tJQqYITSbu0wmhME5vlb98T7Qd1lskqqeD1Kw=="
	if got != want {
		t.Fatalf("argus1 mismatch:\n got %s\nwant %s", got, want)
	}
	got = hongguoLVArgus(
		"aid=8662&device_id=123456789&iid=987654321&version_name=7.4.3.32",
		"d41d8cd98f00b204e9800998ecf8427e", 1700000000, 8662, "123456789", "987654321", 42)
	want = "8oHu8LnZm0OtJJIaSr1427D+yeH70h5aZTVjoSW7MfFi/vdIP6UyDciZym8QCDv2ZeSGexu5vBgTtJcsX7nS4/MvISOAz17b7yRFR9dZOho7FCH0N/68Nk/VRe8hhASFLAD62kSf+w9zDf434z3Mb8xoO0o0mUrOtDa03BPMtKNQkGP16DRt7F4nPcWgqnD4LUd6RUZxqxAO6Zm0wvrfao9S9dZY1MDfCFdu9KbSvY4tFLsNfD9whj4aBlT1RS/ij/HTuDQoWlPles0xjlxSVKS1"
	if got != want {
		t.Fatalf("argus2 mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestHongguoLVLadonMatchesOracle(t *testing.T) {
	if got := hongguoLVLadon(1796361541, 8662, []byte{1, 2, 3, 4}); got != "AQIDBHbc5kJJPUKT4pO3mLapOUbF8APHUjBLe2ja98bNrRn+" {
		t.Fatalf("ladon1 mismatch: %s", got)
	}
	if got := hongguoLVLadon(1700000000, 8662, []byte{0xde, 0xad, 0xbe, 0xef}); got != "3q2+7y+P9z/eHr4BAizVJ4f3B9eH4jru4kjEJTiDlSiIsqER" {
		t.Fatalf("ladon2 mismatch: %s", got)
	}
}

func TestHongguoLVGorgonMatchesOracle(t *testing.T) {
	if got := hongguoLVGorgon("aid=8662&device_id=123&ts=1700000000", nil, 1700000000, 0x1234); got != "8404341240015d54945fd9fe6cc91364e71df6105a4612699350" {
		t.Fatalf("gorgon1 mismatch: %s", got)
	}
	if got := hongguoLVGorgon("aid=8662&device_id=123&ts=1700000000", []byte(`{"video_id":"7690411695105133592"}`), 1700000000, 0xabcd); got != "8404cdab40018a4b873b7c9d261c64089c4ad1b6eb657473e042" {
		t.Fatalf("gorgon2 mismatch: %s", got)
	}
}

func TestHongguoLVTTRoundTrip(t *testing.T) {
	plain := []byte(`{"magic_tag":"ss_app_log","header":{"aid":8662}}`)
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	encrypted, err := hongguoLVTTEncrypt(plain, seed)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := hongguoLVTTDecrypt(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decrypted, plain) {
		t.Fatalf("round trip mismatch: %s", decrypted)
	}
	oracle, err := hex.DecodeString("746305100000000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f58c7f9f669d51745c9d80abfbabeaa28be57c6ae2dd8749aeaa07ba4c10eeec5d2393fd7d3c5b3351f431d03b4a2804549dce59db7610c49636dd254ab3da90b7de214374eda1605a7fae2e24ad024b8ec323ced462b7a733ea76ff557459ccec7b9f25e384c66c814fbe5883d805ac3a7141c1cc075871bc2aec2af2a193dd7f0aab6026ee0c00dee220b8d35b21f28")
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err = hongguoLVTTDecrypt(oracle)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decrypted, plain) {
		t.Fatalf("oracle decrypt mismatch: %s", decrypted)
	}
}
