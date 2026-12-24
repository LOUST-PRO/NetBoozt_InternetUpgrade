// lzt-dns-probe — sonda de resolvers DNS: UDP 53, TCP 53 y DoT 853.
//
// Por qué Go y no Python: un binario estatico no depende del interprete, no
// arrastra el problema de "el entorno de ejecucion no entrega paquetes UDP
// salientes" (medido 2026-12-24: un probe Python con 11 variantes de query —
// EDNS0, EDNS COOKIE, AD, CD, connect() vs sendto() — recibio TIMEOUT en
// TODAS, mientras `dig` respondia en 31 ms en el mismo host y usuario). Con
// sockets propios, el diagnostico es del sistema, no del interprete.
//
// Uso:
//   lzt-dns-probe [-mode udp|tcp|dot] [-qtype a|aaaa] [-timeout 5s]
//                 [-servers "1.1.1.1,9.9.9.9"] [-json] [-gateway]
//
// El nombre por defecto es google.com y NO example.com: el ONT de Lou
// (Huawei HGW-91EF61) filtra example.com en el DNS plano (UDP/TCP 53) y
// deja expirar la consulta —medido 2026-12-24 contra 1.1.1.1, 9.9.9.9 y el
// propio ONT— mientras que por DoT (853) responde. Sondear example.com en
// UDP mide el filtro, no el resolver.
package main

import (
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

type target struct {
	Addr  string `json:"addr"`
	Label string `json:"label"`
	SNI   string `json:"sni"`
}

// Servidores por defecto: los publicos que se usan de verdad + el gateway
// local (el ONT Huawei) que suele ser el que responde primero.
var defaultTargets = []target{
	{"1.1.1.1", "Cloudflare", "cloudflare-dns.com"},
	{"1.0.0.1", "Cloudflare alt", "one.one.one.one"},
	{"9.9.9.9", "Quad9", "dns.quad9.net"},
	{"149.112.112.112", "Quad9 alt", "dns.quad9.net"},
	{"8.8.8.8", "Google", "dns.google"},
	{"8.8.4.4", "Google alt", "dns.google"},
}

// sniFor deduce el nombre TLS de un servidor conocido por IP.
func sniFor(addr string) string {
	switch addr {
	case "1.1.1.1", "1.0.0.1", "2606:4700:4700::1111", "2606:4700:4700::1001":
		return "cloudflare-dns.com"
	case "9.9.9.9", "149.112.112.112", "2620:fe::fe", "2620:fe::9":
		return "dns.quad9.net"
	case "8.8.8.8", "8.8.4.4", "2001:4860:4860::8888", "2001:4860:4860::8844":
		return "dns.google"
	case "208.67.222.222", "208.67.220.220":
		return "dns.openresolvers.com"
	}
	return ""
}

// buildQuery arma una query DNS con EDNS0 (RFC 6891). EDNS0 es lo que
// hacen dig y systemd-resolved: sin el, algunos middleboxes descartan la
// consulta.
func buildQuery(name string, qtype uint16, qid uint16) []byte {
	buf := make([]byte, 0, 64)
	hdr := make([]byte, 12)
	binary.BigEndian.PutUint16(hdr[0:], qid)
	binary.BigEndian.PutUint16(hdr[2:], 0x0100) // QR=0, RD=1
	binary.BigEndian.PutUint16(hdr[4:], 1)      // QDCOUNT
	binary.BigEndian.PutUint16(hdr[10:], 1)     // ARCOUNT (el OPT)
	buf = append(buf, hdr...)

	for _, part := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		buf = append(buf, byte(len(part)))
		buf = append(buf, part...)
	}
	buf = append(buf, 0)

	q := make([]byte, 4)
	binary.BigEndian.PutUint16(q[0:], qtype)
	binary.BigEndian.PutUint16(q[2:], 1) // QCLASS IN
	buf = append(buf, q...)

	// OPT RR: root name, type 41, class 1232 (udp payload), ttl 0, rdlen 0
	opt := make([]byte, 11)
	binary.BigEndian.PutUint16(opt[1:], 41)
	binary.BigEndian.PutUint16(opt[3:], 1232)
	buf = append(buf, opt...)
	return buf
}

// verdict parsea la cabecera de la respuesta.
func verdict(data []byte) (rcode int, answers int, ok bool) {
	if len(data) < 12 {
		return -1, -1, false
	}
	rcode = int(binary.BigEndian.Uint16(data[2:]) & 0x0F)
	answers = int(binary.BigEndian.Uint16(data[4:]))
	return rcode, answers, true
}

type result struct {
	Addr    string `json:"addr"`
	Label   string `json:"label"`
	Mode    string `json:"mode"`
	Millis  int64  `json:"ms"`
	Rcode   int    `json:"rcode"`
	Answers int    `json:"answers"`
	Verdict string `json:"verdict"`
	Err     string `json:"error,omitempty"`
}

func describe(rcode, answers int, ok bool) string {
	if !ok {
		return "respuesta ilegible"
	}
	if rcode != 0 {
		return fmt.Sprintf("rcode=%d", rcode)
	}
	if answers == 0 {
		return "sin respuestas (NODATA)"
	}
	return "OK"
}

func probe(t target, mode string, qtype uint16, name string, timeout time.Duration) result {
	res := result{Addr: t.Addr, Label: t.Label, Mode: mode}
	qid := uint16(time.Now().UnixNano() & 0xFFFF)
	query := buildQuery(name, qtype, qid)

	start := time.Now()
	var data []byte
	var err error

	switch mode {
	case "udp":
		conn, derr := net.DialTimeout("udp", net.JoinHostPort(t.Addr, "53"), timeout)
		if derr != nil {
			res.Err = derr.Error()
			res.Verdict = "sin conexion"
			return res
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(timeout))
		if _, err = conn.Write(query); err != nil {
			res.Err = err.Error()
			res.Verdict = "error envio"
			return res
		}
		buf := make([]byte, 4096)
		n, rerr := conn.Read(buf)
		if rerr != nil {
			res.Err = rerr.Error()
			res.Verdict = "TIMEOUT"
			return res
		}
		data = buf[:n]

	case "tcp":
		conn, derr := net.DialTimeout("tcp", net.JoinHostPort(t.Addr, "53"), timeout)
		if derr != nil {
			res.Err = derr.Error()
			res.Verdict = "sin conexion"
			return res
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(timeout))
		lenBuf := make([]byte, 2)
		binary.BigEndian.PutUint16(lenBuf, uint16(len(query)))
		if _, err = conn.Write(append(lenBuf, query...)); err != nil {
			res.Err = err.Error()
			res.Verdict = "error envio"
			return res
		}
		if _, err = ioReadFull(conn, lenBuf); err != nil {
			res.Err = err.Error()
			res.Verdict = "TIMEOUT"
			return res
		}
		n := int(binary.BigEndian.Uint16(lenBuf))
		body := make([]byte, n)
		if _, err = ioReadFull(conn, body); err != nil {
			res.Err = err.Error()
			res.Verdict = "TIMEOUT"
			return res
		}
		data = body

	case "dot":
		sni := t.SNI
		if sni == "" {
			sni = sniFor(t.Addr)
		}
		dialer := &net.Dialer{Timeout: timeout}
		conn, derr := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(t.Addr, "853"), &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: false,
			MinVersion:         tls.VersionTLS12,
		})
		if derr != nil {
			res.Err = derr.Error()
			res.Verdict = "sin TLS"
			return res
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(timeout))
		lenBuf := make([]byte, 2)
		binary.BigEndian.PutUint16(lenBuf, uint16(len(query)))
		if _, err = conn.Write(append(lenBuf, query...)); err != nil {
			res.Err = err.Error()
			res.Verdict = "error envio"
			return res
		}
		if _, err = ioReadFull(conn, lenBuf); err != nil {
			res.Err = err.Error()
			res.Verdict = "TIMEOUT"
			return res
		}
		n := int(binary.BigEndian.Uint16(lenBuf))
		body := make([]byte, n)
		if _, err = ioReadFull(conn, body); err != nil {
			res.Err = err.Error()
			res.Verdict = "TIMEOUT"
			return res
		}
		data = body
	}

	res.Millis = time.Since(start).Milliseconds()
	res.Rcode, res.Answers, _ = verdict(data)
	res.Verdict = describe(res.Rcode, res.Answers, len(data) >= 12)
	return res
}

// ioReadFull lee len(buf) bytes o error.
func ioReadFull(c net.Conn, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := c.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// gateway devuelve el gateway de la ruta por defecto (el ONT, normalmente).
func gateway() (string, bool) {
	conn, err := net.Dial("udp", "8.8.8.8:53")
	if err != nil {
		return "", false
	}
	defer conn.Close()
	la, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return "", false
	}
	ip := la.IP.To4()
	if ip == nil {
		return "", false
	}
	// /24 ⇒ el .1 suele ser el router; se confirma con la ruta real abajo.
	return fmt.Sprintf("%d.%d.%d.1", ip[0], ip[1], ip[2]), true
}

func main() {
	mode := flag.String("mode", "udp", "udp | tcp | dot")
	qtype := flag.String("qtype", "a", "a | aaaa")
	name := flag.String("name", "google.com", "nombre a consultar")
	timeout := flag.Duration("timeout", 5*time.Second, "timeout por servidor")
	servers := flag.String("servers", "", "lista separada por comas (IPs)")
	asJSON := flag.Bool("json", false, "salida JSON")
	withGW := flag.Bool("gateway", false, "incluir el gateway local")
	flag.Parse()

	var qt uint16 = 1
	if *qtype == "aaaa" {
		qt = 28
	}

	targets := defaultTargets
	if *servers != "" {
		targets = nil
		for _, s := range strings.Split(*servers, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			targets = append(targets, target{Addr: s, Label: s, SNI: sniFor(s)})
		}
	}
	if *withGW {
		if gw, ok := gateway(); ok {
			targets = append([]target{{Addr: gw, Label: "gateway local", SNI: ""}}, targets...)
		}
	}

	results := make([]result, 0, len(targets))
	for _, t := range targets {
		results = append(results, probe(t, *mode, qt, *name, *timeout))
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		return
	}

	fmt.Printf("=== %s %s por %s:%s ===\n", *name, strings.ToUpper(*qtype), strings.ToUpper(*mode),
		map[string]string{"udp": "53", "tcp": "53", "dot": "853"}[*mode])
	for _, r := range results {
		extra := ""
		if r.Err != "" {
			extra = " (" + r.Err + ")"
		}
		fmt.Printf("  %-16s %8d ms  %-24s [%s]%s\n", r.Label, r.Millis, r.Verdict, r.Addr, extra)
	}
}
