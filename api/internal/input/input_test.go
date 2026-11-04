package input

import (
	"strings"
	"testing"
)

const hash = "0123456789abcdef0123456789abcdef01234567"

func TestParseText(t *testing.T) {
	text := "magnet:?xt=urn:btih:" + strings.ToUpper(hash) + "&dn=My+Show\n" +
		"  https://1fichier.com/?abcdefghij \n" +
		"ftp://nope\n" +
		"magnet:?xt=urn:btih:short\n"
	got := ParseText(text)
	if len(got) != 4 {
		t.Fatalf("got %d entries, want 4", len(got))
	}
	if got[0].Kind != KindMagnet || got[0].Err != "" || got[0].Key != "btih:"+hash || got[0].Name != "My Show" {
		t.Errorf("magnet entry wrong: %+v", got[0])
	}
	if got[1].Kind != KindLink || got[1].Err != "" || got[1].Key != "link:https://1fichier.com/?abcdefghij" {
		t.Errorf("link entry wrong: %+v", got[1])
	}
	if got[2].Err == "" {
		t.Errorf("ftp URL should be rejected: %+v", got[2])
	}
	if got[3].Err == "" {
		t.Errorf("short hash should be rejected: %+v", got[3])
	}
}

func TestParseFile(t *testing.T) {
	torrent := []byte("d4:infod4:name1:aee")
	got := ParseFile(`C:\tmp\a.torrent`, torrent)
	if len(got) != 1 || got[0].Kind != KindTorrent || got[0].Err != "" || got[0].Source != "a.torrent" || got[0].Name != "a" {
		t.Fatalf("torrent: %+v", got)
	}
	if bad := ParseFile("b.torrent", []byte("hello")); bad[0].Err == "" {
		t.Error("invalid torrent should be rejected")
	}
	list := ParseFile("list.magnet", []byte("magnet:?xt=urn:btih:"+hash+"\nhttps://example.com/f.zip"))
	if len(list) != 2 || list[0].Err != "" || list[1].Err != "" {
		t.Fatalf("text file: %+v", list)
	}
	if bin := ParseFile("x.bin", []byte{0xff, 0xfe, 0x00}); bin[0].Err == "" {
		t.Error("binary file should be rejected")
	}
	if empty := ParseFile("e.txt", []byte("  \n")); empty[0].Err == "" {
		t.Error("empty text file should be rejected")
	}
}
