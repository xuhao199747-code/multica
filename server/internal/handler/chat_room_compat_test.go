package handler

import "testing"

func TestRuntimeChatRoomCapabilityDetection(t *testing.T) {
	cases := []struct {
		name         string
		metadata     string
		wantRoom     bool
		wantInternal bool
	}{
		{"company 0.13.0", `{"cli_version":"0.13.0","capabilities":["rpc-v1"]}`, false, false},
		{"cloud 0.14.2", `{"cli_version":"0.14.2"}`, false, false},
		{"official v0.16.0 without room", `{"cli_version":"0.16.0"}`, false, false},
		{"fork phase1.45 basic room", `{"cli_version":"0.16.0-phase1.45"}`, true, false},
		{"fork phase1.46 room and internal", `{"cli_version":"0.16.0-phase1.46"}`, true, true},
		{"fork phase1.48 via capability", `{"cli_version":"0.16.0-phase1.48","capabilities":["chat-room-v1","chat-room-internal-v1"]}`, true, true},
		{"dev build via capability", `{"cli_version":"v0.16.0-12-gabcdef","capabilities":["chat-room-v1","chat-room-internal-v1"]}`, true, true},
		{"new basic capability only", `{"cli_version":"dev","capabilities":["chat-room-v1"]}`, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runtimeSupportsChatRoom([]byte(tc.metadata)); got != tc.wantRoom {
				t.Fatalf("runtimeSupportsChatRoom(%s) = %v, want %v", tc.metadata, got, tc.wantRoom)
			}
			if got := runtimeSupportsChatRoomInternal([]byte(tc.metadata)); got != tc.wantInternal {
				t.Fatalf("runtimeSupportsChatRoomInternal(%s) = %v, want %v", tc.metadata, got, tc.wantInternal)
			}
		})
	}
}
