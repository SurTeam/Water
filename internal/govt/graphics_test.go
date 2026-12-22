package govt

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"testing"
)

func tinyPNG(t *testing.T) string {
	t.Helper()
	img:=image.NewRGBA(image.Rect(0,0,2,1))
	img.SetRGBA(0,0,color.RGBA{R:255,A:255})
	img.SetRGBA(1,0,color.RGBA{G:255,A:255})
	var buf bytes.Buffer
	if err:=png.Encode(&buf,img);err!=nil{t.Fatal(err)}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestGraphicsParserDropsIdleCapacity(t *testing.T) {
	var parser graphicsParser
	payload := bytes.Repeat([]byte("A"), 1<<20)
	chunk := append(append([]byte("\x1b_G"), payload...), []byte("\x1b\\")...)
	events := parser.feed(chunk)
	if len(events) != 1 || events[0].kind != graphicsKitty {
		t.Fatalf("events: %#v", events)
	}
	if cap(parser.buffer) != 0 {
		t.Fatalf("idle cap = %d", cap(parser.buffer))
	}

	parser.buffer = make([]byte, 10, 2<<20)
	copy(parser.buffer, []byte("0123456789"))
	if events = parser.feed(nil); len(events) != 0 {
		t.Fatalf("empty feed produced events: %#v", events)
	}
	if string(parser.buffer) != "0123456789" || cap(parser.buffer) != 10 {
		t.Fatalf("live prefix cap=%d body=%q", cap(parser.buffer), parser.buffer)
	}
}

func TestGraphicsParserSurvivesSplitKittySequence(t *testing.T) {
	var parser graphicsParser
	if events:=parser.feed([]byte("prefix\x1b_Ga=T;"));len(events)!=0{
		t.Fatalf("unexpected early events: %#v",events)
	}
	events:=parser.feed([]byte("data\x1b\\suffix"))
	if len(events)!=1 || events[0].kind!=graphicsKitty || string(events[0].payload)!="a=T;data"{
		t.Fatalf("unexpected events: %#v",events)
	}
	if events[0].endOffset!=len("data\x1b\\"){
		t.Fatalf("end offset=%d",events[0].endOffset)
	}
}

func TestKittyQueryIsLiveOnly(t *testing.T) {
	e:=New(80,24,100)
	defer e.Close()
	query:=[]byte("\x1b_Gi=31,a=q\x1b\\")

	e.WriteReplay(query)
	if got:=e.TakeResponses();len(got)!=0{
		t.Fatalf("replay query produced response %q",bytes.Join(got,nil))
	}
	e.Write(query)
	got:=bytes.Join(e.TakeResponses(),nil)
	if !bytes.Contains(got,[]byte("\x1b_Gi=31;OK\x1b\\")){
		t.Fatalf("missing Kitty query response: %q",got)
	}
}

func TestOversizedEncodedImageIsRejectedBeforeRasterAllocation(t *testing.T) {
	img:=image.NewRGBA(image.Rect(0,0,1,1))
	var buf bytes.Buffer
	if err:=png.Encode(&buf,img);err!=nil{t.Fatal(err)}
	raw:=buf.Bytes()
	if string(raw[12:16])!="IHDR"{t.Fatalf("png layout changed: %q",raw[12:16])}
	binary.BigEndian.PutUint32(raw[16:20],4096)
	binary.BigEndian.PutUint32(raw[20:24],4096)
	binary.BigEndian.PutUint32(raw[29:33],crc32.ChecksumIEEE(raw[12:29]))

	cfg,_,err:=image.DecodeConfig(bytes.NewReader(raw))
	if err!=nil || cfg.Width!=4096 || cfg.Height!=4096{
		t.Fatalf("crafted header was not readable: %v %+v",err,cfg)
	}
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	decoded:=decodeEncodedImage(raw)
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if decoded!=nil{t.Fatal("oversized PNG was decoded")}
	if grew:=after.TotalAlloc-before.TotalAlloc; grew>8<<20{
		t.Fatalf("decode allocated %d bytes; header check did not run before the raster",grew)
	}

	e:=New(20,6,100)
	defer e.Close()
	e.Write([]byte("\x1b_Ga=T,f=100;"+base64.StdEncoding.EncodeToString(raw)+"\x1b\\"))
	if len(e.Snapshot().Images)!=0{t.Fatal("oversized PNG became a terminal image")}
}

func TestKittyPNGProducesImagePlacement(t *testing.T) {
	e:=New(20,6,100)
	defer e.Close()
	e.SetCellSize(8,16)
	seq:="\x1b_Ga=T,i=7,f=100;"+tinyPNG(t)+"\x1b\\"
	e.Write([]byte(seq))

	s:=e.Snapshot()
	if len(s.Images)!=1{
		t.Fatalf("images=%d snapshot=%#v",len(s.Images),s.Images)
	}
	img:=s.Images[0]
	if img.PixelWidth!=2 || img.PixelHeight!=1 || img.Width!=1 || img.Height!=1{
		t.Fatalf("unexpected image geometry: %#v",img)
	}
	if len(img.RGBA)!=8 || img.RGBA[0]!=255 || img.RGBA[5]!=255{
		t.Fatalf("unexpected rgba: %v",img.RGBA)
	}
}

func TestItermInlinePNGProducesPlacement(t *testing.T) {
	e:=New(20,6,100)
	defer e.Close()
	seq:="\x1b]1337;File=inline=1;width=2;height=1:"+tinyPNG(t)+"\x07"
	e.Write([]byte(seq))
	s:=e.Snapshot()
	if len(s.Images)!=1{
		t.Fatalf("images=%d",len(s.Images))
	}
	if s.Images[0].Width!=2 || s.Images[0].Height!=1{
		t.Fatalf("unexpected placement: %#v",s.Images[0])
	}
}

func TestSixelDecodesPalettePixel(t *testing.T) {
	e:=New(20,6,100)
	defer e.Close()
	e.Write([]byte("\x1bPq#1;2;100;0;0~\x1b\\"))
	s:=e.Snapshot()
	if len(s.Images)!=1{
		t.Fatalf("images=%d",len(s.Images))
	}
	img:=s.Images[0]
	if img.PixelWidth!=1 || img.PixelHeight!=6{
		t.Fatalf("unexpected sixel geometry: %#v",img)
	}
	if len(img.RGBA)<4 || img.RGBA[0]!=255 || img.RGBA[1]!=0 || img.RGBA[2]!=0 || img.RGBA[3]!=255{
		t.Fatalf("unexpected sixel pixel: %v",img.RGBA[:4])
	}
}


func TestKittyPlacementAdvancesCursorBeforeFollowingText(t *testing.T) {
	e:=New(20,6,100)
	defer e.Close()
	e.SetCellSize(8,16)
	seq:="A\x1b_Ga=T,i=9,f=100,c=1,r=2;"+tinyPNG(t)+"\x1b\\B"
	e.Write([]byte(seq))
	s:=e.Snapshot()

	if len(s.Images)!=1 {
		t.Fatalf("images=%d",len(s.Images))
	}
	// A is on row 0. A two-row image placement advances the cursor so the
	// trailing B from the same PTY chunk is parsed after that movement.
	foundB:=false
	for rowIndex,row:=range s.RowsData {
		for col,cell:=range row.Cells {
			if cell.Text=="B" {
				foundB=true
				if rowIndex<2 {
					t.Fatalf("B remained before graphics cursor advance at row=%d col=%d",rowIndex,col)
				}
			}
		}
	}
	if !foundB { t.Fatal("trailing text missing") }
}


func TestCellPixelQueryUsesConfiguredGeometryAndIsLiveOnly(t *testing.T) {
	e:=New(80,24,100)
	defer e.Close()
	e.SetCellSize(11,23)

	e.WriteReplay([]byte("\x1b[16t"))
	if got:=e.TakeResponses();len(got)!=0 {
		t.Fatalf("replay cell query produced response %q",bytes.Join(got,nil))
	}
	e.Write([]byte("\x1b[1"))
	e.Write([]byte("6t"))
	got:=bytes.Join(e.TakeResponses(),nil)
	if !bytes.Contains(got,[]byte("\x1b[6;23;11t")) {
		t.Fatalf("unexpected cell query response %q",got)
	}
}

func TestAltScreenEraseRemovesImagePlacement(t *testing.T) {
	e:=New(20,6,100)
	defer e.Close()
	e.Write([]byte("\x1b[?1049h"))
	e.Write([]byte("\x1b_Ga=T,i=12,f=100;"+tinyPNG(t)+"\x1b\\"))
	if got:=len(e.Snapshot().Images);got!=1 {
		t.Fatalf("image count before erase=%d",got)
	}
	e.Write([]byte("\x1b[2J"))
	if got:=len(e.Snapshot().Images);got!=0 {
		t.Fatalf("image count after alt-screen erase=%d",got)
	}
}


func TestGraphicsParserDropsPlainTextCarry(t *testing.T) {
	var parser graphicsParser
	if events:=parser.feed(bytes.Repeat([]byte("plain-water-output\n"),4096));len(events)!=0{
		t.Fatalf("plain text produced graphics events: %#v",events)
	}
	if len(parser.buffer)!=0{
		t.Fatalf("plain text retained %d graphics carry bytes",len(parser.buffer))
	}
}

func TestGraphicsParserPreservesSplitIntroducersOnly(t *testing.T) {
	var parser graphicsParser
	if events:=parser.feed([]byte("plain\x1b"));len(events)!=0{
		t.Fatalf("split ESC produced early events: %#v",events)
	}
	if got:=string(parser.buffer);got!="\x1b"{
		t.Fatalf("ESC carry = %q",got)
	}
	if events:=parser.feed([]byte("_"));len(events)!=0{
		t.Fatalf("split Kitty prefix produced early events: %#v",events)
	}
	if got:=string(parser.buffer);got!="\x1b_"{
		t.Fatalf("Kitty prefix carry = %q",got)
	}
	events:=parser.feed([]byte("Ga=T;abc\x1b\\"))
	if len(events)!=1 || events[0].kind!=graphicsKitty || string(events[0].payload)!="a=T;abc"{
		t.Fatalf("split Kitty event = %#v",events)
	}
}

func TestGraphicsParserDoesNotTreatSplitUTF8ContinuationAsC1(t *testing.T) {
	var parser graphicsParser
	// U+009F encodes as C2 9F. Split exactly between those bytes, then put a
	// literal G after it; without UTF-8 carry this can be mistaken for raw
	// C1 APC (9F) + Kitty selector G.
	if events:=parser.feed([]byte{0xc2});len(events)!=0{
		t.Fatalf("UTF-8 lead produced graphics event: %#v",events)
	}
	if len(parser.buffer)!=1 || parser.buffer[0]!=0xc2{
		t.Fatalf("UTF-8 lead carry = %x",parser.buffer)
	}
	if events:=parser.feed([]byte{0x9f,'G','x'});len(events)!=0{
		t.Fatalf("UTF-8 continuation misdetected as C1 Kitty: %#v",events)
	}
	if len(parser.buffer)!=0{
		t.Fatalf("completed UTF-8 text retained carry: %x",parser.buffer)
	}
}

func TestGraphicsParserSupportsSplitRawC1Kitty(t *testing.T) {
	var parser graphicsParser
	if events:=parser.feed([]byte{0x9f});len(events)!=0{
		t.Fatalf("raw C1 APC produced early event: %#v",events)
	}
	events:=parser.feed(append([]byte("Ga=T;abc"),0x9c))
	if len(events)!=1 || events[0].kind!=graphicsKitty || string(events[0].payload)!="a=T;abc"{
		t.Fatalf("raw C1 Kitty event = %#v",events)
	}
}

func TestDA1AdvertisesSixelLiveOnly(t *testing.T) {
	e := New(80, 24, 100)
	defer e.Close()

	e.WriteReplay([]byte("\x1b[c"))
	if got := e.TakeResponses(); len(got) != 0 {
		t.Fatalf("replay DA1 produced response %q", bytes.Join(got, nil))
	}
	e.Write([]byte("\x1b[c"))
	if got := string(bytes.Join(e.TakeResponses(), nil)); got != "\x1b[?62;4c" {
		t.Fatalf("DA1 response = %q, want %q", got, "\x1b[?62;4c")
	}
}

func TestOverwritingSixelFrameEvictsOccludedAndOrdersSnapshots(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	e.SetCellSize(8, 16)

	// Two full-frame sixel updates at (1,1): second completely occludes first.
	e.Write([]byte("\x1b[1;1H\x1bPq#1;2;100;0;0~\x1b\\"))
	firstBytes := e.ImageBytes()
	e.Write([]byte("\x1b[1;1H\x1bPq#1;2;0;100;0~\x1b\\"))
	s := e.Snapshot()
	if len(s.Images) != 1 {
		t.Fatalf("expected occluded sixel frame to be evicted, got %d images", len(s.Images))
	}
	if e.ImageBytes() != firstBytes {
		t.Fatalf("stored bytes grew across overwritten frames: got %d want %d", e.ImageBytes(), firstBytes)
	}
	if s.Images[0].RGBA[0] != 0 || s.Images[0].RGBA[1] != 255 {
		t.Fatalf("expected latest green pixel, got %v", s.Images[0].RGBA[:4])
	}

	// Non-occluded placements must be returned in ascending render ID order.
	e.Write([]byte("\x1b[2;1H\x1bPq#1;2;0;0;100~\x1b\\"))
	e.Write([]byte("\x1b[3;1H\x1bPq#1;2;100;100;0~\x1b\\"))
	s = e.Snapshot()
	if len(s.Images) != 3 {
		t.Fatalf("images = %d, want 3", len(s.Images))
	}
	for i := 1; i < len(s.Images); i++ {
		if s.Images[i].ID <= s.Images[i-1].ID {
			t.Fatalf("images not in ascending ID order: %+v", s.Images)
		}
	}
}

func TestAltScreenEnterAndErasePreservesFollowingImageInSameChunk(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	e.SetCellSize(8, 16)
	e.Write([]byte("\x1b[?1049h\x1b[2J\x1b_Ga=T,i=15,f=100;" + tinyPNG(t) + "\x1b\\"))
	if got := len(e.Snapshot().Images); got != 1 {
		t.Fatalf("images after alt-screen enter+erase+image = %d, want 1", got)
	}
}

func TestKittyNegativeZIndexOrderingOcclusionAndDelete(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	e.SetCellSize(8, 16)

	// Place a foreground (z=0) image first, then a background (z=-1) image at the
	// same cell. Different z-indices must not evict each other, and snapshots
	// must sort by ZIndex ascending (underlay first).
	e.Write([]byte("\x1b[1;1H\x1b_Ga=T,i=1,f=100,c=2,r=2,C=1;" + tinyPNG(t) + "\x1b\\"))
	e.Write([]byte("\x1b[1;1H\x1b_Ga=T,i=2,z=-1,f=100,c=2,r=2,C=1;" + tinyPNG(t) + "\x1b\\"))
	s := e.Snapshot()
	if len(s.Images) != 2 {
		t.Fatalf("images = %d, want 2", len(s.Images))
	}
	if s.Images[0].ZIndex != -1 || s.Images[1].ZIndex != 0 {
		t.Fatalf("unexpected z-order: %+v", []int32{s.Images[0].ZIndex, s.Images[1].ZIndex})
	}

	// Overwriting at the same z=-1 must evict the older z=-1 frame while keeping z=0.
	e.Write([]byte("\x1b[1;1H\x1b_Ga=T,i=3,z=-1,f=100,c=2,r=2,C=1;" + tinyPNG(t) + "\x1b\\"))
	s = e.Snapshot()
	if len(s.Images) != 2 || s.Images[0].ZIndex != -1 || s.Images[1].ZIndex != 0 {
		t.Fatalf("after z=-1 overwrite: images = %d z = %v", len(s.Images), s.Images)
	}

	// d=Z,z=-1 deletes only z=-1 placements and frees their image data.
	e.Write([]byte("\x1b_Ga=d,d=Z,z=-1\x1b\\"))
	s = e.Snapshot()
	if len(s.Images) != 1 || s.Images[0].ZIndex != 0 {
		t.Fatalf("after d=Z,z=-1: images = %+v", s.Images)
	}
}

func TestKittyDefaultsToRGBA32WhenFormatOmittedWithDimensions(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	e.SetCellSize(8, 16)
	raw := []byte{10, 20, 30, 255}
	e.Write([]byte("\x1b_Ga=T,z=-1,s=1,v=1,C=1;" + base64.StdEncoding.EncodeToString(raw) + "\x1b\\"))
	s := e.Snapshot()
	if len(s.Images) != 1 || s.Images[0].ZIndex != -1 || !bytes.Equal(s.Images[0].RGBA, raw) {
		t.Fatalf("unexpected default-RGBA32 image: %+v", s.Images)
	}
}

func TestKittyDeleteByCursorCellColumnAndRow(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	e.SetCellSize(8, 16)

	// Place three 2x1 images at (row=1,col=1), (row=2,col=5), (row=4,col=9).
	e.Write([]byte("\x1b[1;1H\x1b_Ga=T,i=1,f=100,c=2,r=1,C=1;" + tinyPNG(t) + "\x1b\\"))
	e.Write([]byte("\x1b[2;5H\x1b_Ga=T,i=2,f=100,c=2,r=1,C=1;" + tinyPNG(t) + "\x1b\\"))
	e.Write([]byte("\x1b[4;9H\x1b_Ga=T,i=3,f=100,c=2,r=1,C=1;" + tinyPNG(t) + "\x1b\\"))
	if got := len(e.Snapshot().Images); got != 3 {
		t.Fatalf("initial images = %d, want 3", got)
	}

	// d=C deletes the image under the cursor (row=1, col=2).
	e.Write([]byte("\x1b[1;2H\x1b_Ga=d,d=C\x1b\\"))
	if got := len(e.Snapshot().Images); got != 2 {
		t.Fatalf("after d=C: images = %d, want 2", got)
	}

	// d=P at (x=5, y=2) deletes the second image.
	e.Write([]byte("\x1b_Ga=d,d=P,x=5,y=2\x1b\\"))
	if got := len(e.Snapshot().Images); got != 1 {
		t.Fatalf("after d=P: images = %d, want 1", got)
	}

	// d=Y at y=4 deletes the third image.
	e.Write([]byte("\x1b_Ga=d,d=Y,y=4\x1b\\"))
	if got := len(e.Snapshot().Images); got != 0 || e.ImageBytes() != 0 {
		t.Fatalf("after d=Y: images = %d bytes = %d", len(e.Snapshot().Images), e.ImageBytes())
	}
}

func TestItermDoNotMoveCursorAndWrappedBase64(t *testing.T) {
	e := New(20, 6, 100)
	defer e.Close()
	b64 := tinyPNG(t)
	wrapped := b64[:4] + "\n" + b64[4:]
	e.Write([]byte("\x1b[2;3H\x1b]1337;File=inline=1;width=2;height=2;doNotMoveCursor=1:" + wrapped + "\x07"))
	s := e.Snapshot()
	if len(s.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(s.Images))
	}
	if s.CursorY != 1 || s.CursorX != 2 {
		t.Fatalf("doNotMoveCursor moved cursor to (%d,%d), want (2,1)", s.CursorX, s.CursorY)
	}
}

func TestKittyCodexRecap2026FrameSequence(t *testing.T) {
	e := New(40, 12, 100)
	defer e.Close()
	e.SetCellSize(8, 16)

	b64 := tinyPNG(t)
	if len(b64) < 8 {
		t.Fatalf("unexpected tinyPNG base64 length: %d", len(b64))
	}
	mid := len(b64) / 2
	chunk1, chunk2 := b64[:mid], b64[mid:]

	var frame bytes.Buffer
	frame.WriteString("\x1b[?1049h\x1b[?2026h\x1b[?7l\x1b[48;2;3;10;24m\x1b[2J")
	frame.WriteString("\x1b[2;3H")
	frame.WriteString("\x1b_Ga=T,z=-1,t=d,f=100,c=10,r=4,q=2,i=49376,m=1,C=1;" + chunk1 + "\x1b\\")
	frame.WriteString("\x1b_Gm=0,q=2;" + chunk2 + "\x1b\\")
	frame.WriteString("\x1b[3;5H\x1b[0;1;38;2;234;176;109;48;2;3;10;24m2026\x1b[0m\x1b[?7h\x1b[?2026l")

	e.Write(frame.Bytes())
	s := e.Snapshot()
	if !s.AltScreen {
		t.Fatalf("expected alt screen active")
	}
	if len(s.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(s.Images))
	}
	img := s.Images[0]
	if img.ZIndex != -1 || img.Row != 1 || img.Column != 2 || img.Width != 10 || img.Height != 4 {
		t.Fatalf("unexpected recap image placement: %+v", img)
	}
	// Verify overlay text and RGB(3,10,24) background survived BCE and image placement.
	row := s.RowsData[2]
	if row.Cells[4].Text != "2" || row.Cells[5].Text != "0" || row.Cells[6].Text != "2" || row.Cells[7].Text != "6" {
		t.Fatalf("overlay text missing at row 2 col 4..7: %+v", row.Cells[4:8])
	}
	wantBg := Color{Mode: ColorRGB, Value: uint32(3)<<16 | uint32(10)<<8 | uint32(24)}
	if row.Cells[4].BG != wantBg {
		t.Fatalf("overlay cell bg = %+v, want %+v", row.Cells[4].BG, wantBg)
	}
	// Verify a blank cleared cell also retains RGB(3,10,24) background.
	if s.RowsData[0].Cells[0].BG != wantBg {
		t.Fatalf("margin cell bg = %+v, want %+v", s.RowsData[0].Cells[0].BG, wantBg)
	}

	// Verify cleanup sequence emitted by Recap on exit removes the image and frees bytes.
	e.Write([]byte("\x1b_Ga=d,d=I,i=49376,q=2;\x1b\\"))
	s = e.Snapshot()
	if len(s.Images) != 0 || e.ImageBytes() != 0 {
		t.Fatalf("after recap delete: images = %d bytes = %d", len(s.Images), e.ImageBytes())
	}
}
