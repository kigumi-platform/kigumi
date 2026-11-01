package entityref

import "testing"

func TestParse(t *testing.T) {
	tests := []struct {
		name, in, kind string
		want           Ref
		wantErr        bool
	}{
		{name: "name", in: "alice", kind: "user", want: Ref{"user", "default", "alice"}},
		{name: "ns/name", in: "team/alice", kind: "user", want: Ref{"user", "team", "alice"}},
		{name: "kind:name", in: "group:dev", kind: "user", want: Ref{"group", "default", "dev"}},
		{name: "kind:ns/name", in: "user:default/alice", kind: "group", want: Ref{"user", "default", "alice"}},
		{name: "lowercased", in: "User:Team/Alice", kind: "group", want: Ref{"user", "team", "alice"}},
		{name: "dots dashes underscores", in: "a.b-c_d", kind: "user", want: Ref{"user", "default", "a.b-c_d"}},
		{name: "single char", in: "a", kind: "user", want: Ref{"user", "default", "a"}},
		{name: "empty", in: "", kind: "user", wantErr: true},
		{name: "empty name", in: "user:", kind: "user", wantErr: true},
		{name: "empty namespace", in: "/alice", kind: "user", wantErr: true},
		{name: "empty kind", in: ":alice", kind: "user", wantErr: true},
		{name: "too many slashes", in: "a/b/c", kind: "user", wantErr: true},
		{name: "too many colons", in: "user:a:b", kind: "user", wantErr: true},
		{name: "leading dash", in: "-alice", kind: "user", wantErr: true},
		{name: "trailing dot", in: "alice.", kind: "user", wantErr: true},
		{name: "space", in: "al ice", kind: "user", wantErr: true},
		{name: "unicode", in: "alicé", kind: "user", wantErr: true},
		{name: "bad namespace", in: "user:bad ns/alice", kind: "user", wantErr: true},
		{name: "bad kind", in: "us er:alice", kind: "user", wantErr: true},
		{name: "64 chars", in: repeat("a", 64), kind: "user", want: Ref{"user", "default", repeat("a", 64)}},
		{name: "65 chars", in: repeat("a", 65), kind: "user", wantErr: true},
		{name: "newline", in: "alice\n", kind: "user", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.in, tc.kind)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}

func TestString(t *testing.T) {
	if got := (Ref{"user", "default", "alice"}).String(); got != "user:default/alice" {
		t.Errorf("got %q", got)
	}
}
