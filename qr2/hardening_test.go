package qr2

import (
	"encoding/binary"
	"net"
	"openpak/wfc-common/common"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/linkdata/deadlock"
	"gvisor.dev/gvisor/pkg/sleep"
)

type mockPacketConn struct {
	mu      sync.Mutex
	packets [][]byte
}

func (m *mockPacketConn) ReadFrom([]byte) (int, net.Addr, error) { return 0, nil, net.ErrClosed }
func (m *mockPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(p))
	copy(cp, p)
	m.packets = append(m.packets, cp)
	return len(p), nil
}
func (m *mockPacketConn) Close() error                       { return nil }
func (m *mockPacketConn) LocalAddr() net.Addr                { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 27900} }
func (m *mockPacketConn) SetDeadline(time.Time) error        { return nil }
func (m *mockPacketConn) SetReadDeadline(time.Time) error    { return nil }
func (m *mockPacketConn) SetWriteDeadline(time.Time) error   { return nil }
func (m *mockPacketConn) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.packets)
}

func resetAllQR2State(t *testing.T) {
	t.Helper()
	mutex.Lock()
	sessions = map[uint64]*Session{}
	sessionBySearchID = map[uint64]*Session{}
	logins = map[uint32]*LoginInfo{}
	groups = map[string]*Group{}
	retired = map[string]time.Time{}
	mutex.Unlock()
	SetGPErrorCallback(func(uint32, string) {})
	t.Cleanup(func() {
		mutex.Lock()
		sessions = map[uint64]*Session{}
		sessionBySearchID = map[uint64]*Session{}
		logins = map[uint32]*LoginInfo{}
		groups = map[string]*Group{}
		retired = map[string]time.Time{}
		mutex.Unlock()
		SetGPErrorCallback(func(uint32, string) {})
	})
}

func newTestSession(addrStr string, pid uint32, searchID uint64, game string) (*Session, *LoginInfo) {
	udpAddr, _ := net.ResolveUDPAddr("udp", addrStr)
	login := &LoginInfo{
		ProfileID:           pid,
		Generation:          "gen-" + strconv.FormatUint(uint64(pid), 10),
		GPPublicIP:          udpAddr.IP.String() + ":5000",
		DeviceAuthenticated: true,
	}
	sess := &Session{
		SessionID:       100 + pid,
		SearchID:        searchID,
		Addr:            *udpAddr,
		Authenticated:   true,
		LastKeepAlive:   time.Now().UTC().Unix(),
		login:           login,
		Data:            map[string]string{"gamename": game, "dwc_pid": strconv.FormatUint(uint64(pid), 10), "publicip": func() string { ip, _ := common.IPFormatToString(addrStr); return ip }()},
		messageMutex:    &deadlock.Mutex{},
		messageAckWaker: &sleep.Waker{},
	}
	login.session = sess
	mutex.Lock()
	logins[pid] = login
	sessions[makeLookupAddr(addrStr)] = sess
	sessionBySearchID[searchID] = sess
	mutex.Unlock()
	return sess, login
}

func buildMatchPacket(version uint32, cmd byte, senderAddr string, senderPID uint32, body []byte) []byte {
	ipInt, port := common.IPFormatToInt(senderAddr)
	pkt := make([]byte, 0x14)
	copy(pkt[0:4], []byte("SBCM"))
	binary.LittleEndian.PutUint32(pkt[4:8], version)
	pkt[8] = cmd
	pkt[9] = byte(len(body))
	binary.LittleEndian.PutUint16(pkt[10:12], port)
	binary.BigEndian.PutUint32(pkt[12:16], uint32(ipInt))
	binary.LittleEndian.PutUint32(pkt[16:20], senderPID)
	return append(pkt, body...)
}

func TestSetProfileIDBlocksHijackAndRemoteKick(t *testing.T) {
	resetAllQR2State(t)

	victimSess, victimLogin := newTestSession("198.51.100.10:27900", 1001, 10, "mariokartwii")

	var kickedPID uint32
	SetGPErrorCallback(func(pid uint32, reason string) {
		kickedPID = pid
	})

	// Attacker from different IP sends invalid ELO and claims victim's dwc_pid with empty gpcmIP.
	attackerAddr, _ := net.ResolveUDPAddr("udp", "203.0.113.99:40000")
	attackerSess := &Session{
		Addr: *attackerAddr,
		Data: map[string]string{"gamename": "mariokartwii", "rk": "vs", "ev": "99999"},
	}

	mutex.Lock()
	ok := attackerSess.setProfileID("test", "1001", "")
	mutex.Unlock()

	if ok {
		t.Fatal("attacker from different IP bound to victim's dwc_pid")
	}
	if kickedPID != 0 {
		t.Fatalf("attacker triggered remote kick on victim PID %d", kickedPID)
	}
	if victimLogin.session != victimSess {
		t.Fatal("victim session was evicted by spoofed setProfileID")
	}
	mutex.Lock()
	_, victimStillPresent := sessions[makeLookupAddr("198.51.100.10:27900")]
	mutex.Unlock()
	if !victimStillPresent {
		t.Fatal("victim session removed from sessions map")
	}
}

func TestHeartbeatShortAndMissingSessionNoPanic(t *testing.T) {
	resetAllQR2State(t)
	conn := &mockPacketConn{}
	addr, _ := net.ResolveUDPAddr("udp", "198.51.100.20:30000")

	// Short heartbeat must not panic.
	heartbeat("test", conn, *addr, []byte{HeartbeatRequest, 1, 2})

	// Heartbeat with unknown key when setSessionData fails (invalid dwc_pid) must not panic.
	payload := append([]byte{HeartbeatRequest, 0, 0, 0, 1}, []byte("gamename\x00mariokartwii\x00unknown\x009999\x00dwc_pid\x009999\x00")...)
	heartbeat("test", conn, *addr, payload)
}

func TestChallengeValidation(t *testing.T) {
	resetAllQR2State(t)

	// Load a temporary game_list.tsv with a known secret key.
	dir := t.TempDir()
	tsv := filepath.Join(dir, "game_list.tsv")
	if err := os.WriteFile(tsv, []byte("Mario Kart Wii\tmariokartwii\t1687\tHA6zkS\t1\tkey\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WFC_GAME_LIST_FILE", tsv)
	common.ReadGameList()

	conn := &mockPacketConn{}
	addr, _ := net.ResolveUDPAddr("udp", "198.51.100.30:27900")
	challenge := "ABCDEF00C633641E6CFC"
	sess := &Session{
		SessionID:       0x11223344,
		Addr:            *addr,
		Challenge:       challenge,
		Authenticated:   false,
		Data:            map[string]string{"gamename": "mariokartwii"},
		messageMutex:    &deadlock.Mutex{},
		messageAckWaker: &sleep.Waker{},
	}
	mutex.Lock()
	sessions[makeLookupAddr(addr.String())] = sess
	mutex.Unlock()

	sendChallengeReply := func(sid uint32, resp string) {
		pkt := make([]byte, 5)
		pkt[0] = ChallengeRequest
		binary.BigEndian.PutUint32(pkt[1:5], sid)
		pkt = append(pkt, []byte(resp)...)
		pkt = append(pkt, 0)
		waitGroup.Add(1)
		handleConnection(conn, *addr, pkt)
	}

	// Empty response rejected.
	sendChallengeReply(0x11223344, "")
	if sess.Authenticated {
		t.Fatal("empty challenge response authenticated session")
	}
	// Wrong session ID rejected.
	validTrunc, _ := common.QR2ChallengeResponse(challenge, "HA6zkS")
	sendChallengeReply(0xDEADBEEF, validTrunc)
	if sess.Authenticated {
		t.Fatal("wrong session ID authenticated session")
	}
	// Wrong response rejected.
	sendChallengeReply(0x11223344, "WRONGCHALLENGE1234567890")
	if sess.Authenticated {
		t.Fatal("wrong challenge response authenticated session")
	}
	// Valid gsseckey response accepted.
	sendChallengeReply(0x11223344, validTrunc)
	if !sess.Authenticated {
		t.Fatal("valid challenge response rejected")
	}
	if conn.count() != 1 {
		t.Fatalf("expected 1 ClientRegisteredReply, got %d", conn.count())
	}
}

func TestSendClientMessageLockingAndRejectionNeverTransmits(t *testing.T) {
	resetAllQR2State(t)
	conn := &mockPacketConn{}
	origConn := masterConn
	masterConn = conn
	t.Cleanup(func() { masterConn = origConn })

	host, _ := newTestSession("198.51.100.1:27900", 101, 1001, "mariokartwii")
	joiner, _ := newTestSession("198.51.100.2:27900", 102, 1002, "mariokartwii")
	member, _ := newTestSession("198.51.100.3:27900", 103, 1003, "mariokartwii")

	// Set up a group with host as server and member as non-host player.
	grp := &Group{
		GroupID:   1,
		GroupName: "ROOM01",
		GameName:  "mariokartwii",
		MatchType: "0",
		server:    host,
		players:   map[*Session]bool{host: true, member: true},
	}
	host.groupPointer = grp
	host.GroupName = grp.GroupName
	host.Data["+joinindex"] = "0"
	member.groupPointer = grp
	member.GroupName = grp.GroupName
	member.Data["+joinindex"] = "1"
	groups[grp.GroupName] = grp

	// 1. Test setProfileID under mutex when checkValidRating fails (previously double-unlocked mutex!).
	badSenderAddr, _ := net.ResolveUDPAddr("udp", "198.51.100.9:27900")
	badLogin := &LoginInfo{ProfileID: 109, GPPublicIP: "198.51.100.9:5000", DeviceAuthenticated: true}
	badSender := &Session{
		SessionID:       209,
		SearchID:        1009,
		Addr:            *badSenderAddr,
		Authenticated:   true,
		Data:            map[string]string{"gamename": "mariokartwii", "rk": "vs", "ev": "99999"},
		messageMutex:    &deadlock.Mutex{},
		messageAckWaker: &sleep.Waker{},
	}
	mutex.Lock()
	logins[109] = badLogin
	sessions[makeLookupAddr("198.51.100.9:27900")] = badSender
	sessionBySearchID[1009] = badSender
	mutex.Unlock()

	kicked := uint32(0)
	SetGPErrorCallback(func(pid uint32, reason string) { kicked = pid })
	pkt := buildMatchPacket(90, common.MatchCancel, "198.51.100.9:27900", 109, nil)
	SendClientMessage("198.51.100.9:44444", host.SearchID, pkt)
	if kicked != 109 {
		t.Fatalf("expected invalid rating sender 109 to be kicked cleanly without panic, got %d", kicked)
	}
	if conn.count() != 0 {
		t.Fatalf("rejected packet was transmitted (%d writes)", conn.count())
	}

	// 2. Non-host member trying to send SC_CLOSE_CL, SC_CONN_BLOCK, NEW_PID_AID, or SUSPEND_MATCH must be rejected and NOT transmitted.
	scCloseBody := binary.LittleEndian.AppendUint32(nil, 102)
	SendClientMessage("198.51.100.3:40000", host.SearchID, buildMatchPacket(90, common.MatchServerCloseClient, "198.51.100.3:27900", 103, scCloseBody))
	SendClientMessage("198.51.100.3:40000", host.SearchID, buildMatchPacket(90, common.MatchServerConnBlock, "198.51.100.3:27900", 103, nil))
	SendClientMessage("198.51.100.3:40000", host.SearchID, buildMatchPacket(90, common.MatchNewPidAid, "198.51.100.3:27900", 103, scCloseBody))

	suspendBody := make([]byte, 8)
	binary.LittleEndian.PutUint32(suspendBody[0:4], 101) // forged host PID
	binary.LittleEndian.PutUint32(suspendBody[4:8], 1)
	SendClientMessage("198.51.100.3:40000", host.SearchID, buildMatchPacket(90, common.MatchSuspendMatch, "198.51.100.3:27900", 103, suspendBody))

	if conn.count() != 0 {
		t.Fatalf("host-only match commands from non-host were transmitted (%d writes)", conn.count())
	}

	// 3. Forged MatchResvOK without reservation must NOT transmit.
	resvOKData := common.MatchCommandData{
		Version: 90,
		Command: common.MatchResvOK,
		ResvOK: &common.MatchCommandDataResvOK{
			ProfileID:  103,
			PublicIP:   uint32(func() int32 { ip, _ := common.IPFormatToInt("198.51.100.3:27900"); return ip }()),
			PublicPort: 27900,
			LocalPort:  27900,
			GroupID:    999,
		},
	}
	resvOKBody, _ := common.EncodeMatchCommand(common.MatchResvOK, resvOKData)
	SendClientMessage("198.51.100.3:40000", joiner.SearchID, buildMatchPacket(90, common.MatchResvOK, "198.51.100.3:27900", 103, resvOKBody))
	if conn.count() != 0 {
		t.Fatalf("forged RESV_OK was transmitted (%d writes)", conn.count())
	}

	// 4. NATNEG cookie packet from unknown IP or different game must be dropped.
	nnCookie := []byte{0xfd, 0xfc, 0x00, 0x00, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04}
	SendClientMessage("203.0.113.55:12345", host.SearchID, nnCookie)
	_, _ = newTestSession("198.51.100.4:27900", 104, 1004, "mariokartds")
	SendClientMessage("198.51.100.4:12345", host.SearchID, nnCookie)
	if conn.count() != 0 {
		t.Fatalf("unauthorized NATNEG cookie packet was transmitted (%d writes)", conn.count())
	}

	// 5. Strict x strict reservation must be rejected and NOT transmitted.
	host.NATClass = common.NATClassStrict
	joiner.NATClass = common.NATClassStrict
	resvData := common.MatchCommandData{
		Version: 90,
		Command: common.MatchReservation,
		Reservation: &common.MatchCommandDataReservation{
			MatchType:   0,
			HasPublicIP: true,
			PublicIP:    uint32(func() int32 { ip, _ := common.IPFormatToInt("198.51.100.2:27900"); return ip }()),
			PublicPort:  27900,
			LocalPort:   27900,
		},
	}
	resvBody, _ := common.EncodeMatchCommand(common.MatchReservation, resvData)
	SendClientMessage("198.51.100.2:40000", host.SearchID, buildMatchPacket(90, common.MatchReservation, "198.51.100.2:27900", 102, resvBody))
	if conn.count() != 0 {
		t.Fatalf("NAT-incompatible reservation was transmitted (%d writes)", conn.count())
	}
}

func TestGroupHardeningStatusResvOKNATReportAndMKWSelect(t *testing.T) {
	resetAllQR2State(t)

	host, _ := newTestSession("198.51.100.1:27900", 201, 2001, "mariokartwii")
	member, _ := newTestSession("198.51.100.2:27900", 202, 2002, "mariokartwii")
	outsider, _ := newTestSession("198.51.100.3:27900", 203, 2003, "mariokartwii")

	grp := &Group{
		GroupID:   42,
		GroupName: "ROOM42",
		GameName:  "mariokartwii",
		MatchType: "0",
		server:    host,
		players:   map[*Session]bool{host: true, member: true},
	}
	host.groupPointer = grp
	host.GroupName = grp.GroupName
	host.Data["+joinindex"] = "0"
	member.groupPointer = grp
	member.GroupName = grp.GroupName
	member.Data["+joinindex"] = "1"
	groups[grp.GroupName] = grp

	// 1. ProcessGPStatusUpdate with spoofed senderIP pointing to host must NOT remove host from group.
	outsider.login.session = nil
	ProcessGPStatusUpdate(203, makeLookupAddr("198.51.100.1:27900"), "0")
	if host.groupPointer != grp {
		t.Fatal("spoofed ProcessGPStatusUpdate removed host from group")
	}
	outsider.login.session = outsider

	// 2. ProcessGPResvOK from non-host member must fail and not mutate group.GroupID or move outsider.
	ok := ProcessGPResvOK(90, common.MatchCommandDataReservation{}, common.MatchCommandDataResvOK{GroupID: 999},
		makeLookupAddr("198.51.100.2:27900"), 202, makeLookupAddr("198.51.100.3:27900"), 203)
	if ok {
		t.Fatal("non-host member succeeded ProcessGPResvOK")
	}
	if grp.GroupID != 42 || outsider.groupPointer != nil {
		t.Fatalf("non-host ProcessGPResvOK mutated group state: groupID=%d outsiderGroup=%v", grp.GroupID, outsider.groupPointer)
	}

	// 3. ProcessNATNEGReportWithNAT: strict joiner failing against open host must NOT penalize host.
	ProcessNATNEGReportWithNAT(0, "198.51.100.1:27900", "198.51.100.2:27900", common.NATClassOpen, common.NATClassStrict)
	if host.Data["+conn_fail"] != "" && host.Data["+conn_fail"] != "0" {
		t.Fatalf("open host was penalized for strict peer failure: +conn_fail=%q", host.Data["+conn_fail"])
	}
	if member.Data["+conn_fail"] != "1" {
		t.Fatalf("strict peer +conn_fail = %q, want 1", member.Data["+conn_fail"])
	}
	if host.Data["+natclass"] != common.NATClassOpen || member.Data["+natclass"] != common.NATClassStrict {
		t.Fatalf("NAT classes not stored: host=%q member=%q", host.Data["+natclass"], member.Data["+natclass"])
	}

	// 4. checkReservationAllowed: strict x moderate refused, same-LAN strict x strict allowed, unknown fails open.
	outsider.NATClass = common.NATClassModerate
	if got := checkReservationAllowed("test", member, outsider, 0); got != "nat_incompatible" {
		t.Fatalf("strict x moderate = %q, want nat_incompatible", got)
	}
	sameLANPeer, _ := newTestSession("198.51.100.2:28000", 204, 2004, "mariokartwii")
	sameLANPeer.NATClass = common.NATClassStrict
	if got := checkReservationAllowed("test", member, sameLANPeer, 0); got != "ok" {
		t.Fatalf("same-LAN strict x strict = %q, want ok", got)
	}
	unknownPeer, _ := newTestSession("198.51.100.5:27900", 205, 2005, "mariokartwii")
	if got := checkReservationAllowed("test", member, unknownPeer, 0); got != "ok" {
		t.Fatalf("strict x unknown = %q, want ok (fail-open)", got)
	}

	// 5. ProcessMKWSelectRecord: non-host ignored, host accepted.
	ProcessMKWSelectRecord(202, "wl:mkw_select_course", "15")
	if grp.MKWRaceNumber != 0 || grp.MKWCourseID != 0 {
		t.Fatalf("non-host modified MKW race state: race=%d course=%d", grp.MKWRaceNumber, grp.MKWCourseID)
	}
	ProcessMKWSelectRecord(201, "wl:mkw_select_course", "15")
	ProcessMKWSelectRecord(201, "wl:mkw_select_cc", "2")
	if grp.MKWRaceNumber != 1 || grp.MKWCourseID != 15 || grp.MKWEngineClassID != 2 {
		t.Fatalf("host MKW select not applied: race=%d course=%d cc=%d", grp.MKWRaceNumber, grp.MKWCourseID, grp.MKWEngineClassID)
	}

	// 6. IsGroupHost check.
	if !IsGroupHost(201, 202) {
		t.Fatal("expected host 201 to be recognized as group host for 202")
	}
	if IsGroupHost(202, 201) {
		t.Fatal("non-host 202 recognized as group host")
	}
}
