package main

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"time"

	utls "github.com/refraction-networking/utls"
)

const testURL = "https://listing-detail-page.funda.io/api/v4/listing/object/nl/tinyId/43117443"

// fundaSpec returns a utls ClientHelloSpec matching the Funda Android app JA3:
// 771,4867-4865-4866-52393-52392-49195-49199-49196-49200-49161-49171-49162-49172-156-157-47-53,
// 0-23-65281-10-11-35-13-51-45-43,29-23-24,0
func fundaSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		TLSVersMin: utls.VersionTLS12,
		TLSVersMax: utls.VersionTLS13,
		CipherSuites: []uint16{
			// TLS 1.3
			0x1303, // TLS_CHACHA20_POLY1305_SHA256
			0x1301, // TLS_AES_128_GCM_SHA256
			0x1302, // TLS_AES_256_GCM_SHA384
			// ECDHE ChaCha20
			0xCCA9, // TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256
			0xCCA8, // TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256
			// ECDHE GCM
			0xC02B, // TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256
			0xC02F, // TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256
			0xC02C, // TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384
			0xC030, // TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384
			// ECDHE CBC
			0xC009, // TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA
			0xC013, // TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA
			0xC00A, // TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA
			0xC014, // TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA
			// RSA
			0x009C, // TLS_RSA_WITH_AES_128_GCM_SHA256
			0x009D, // TLS_RSA_WITH_AES_256_GCM_SHA384
			0x002F, // TLS_RSA_WITH_AES_128_CBC_SHA
			0x0035, // TLS_RSA_WITH_AES_256_CBC_SHA
		},
		CompressionMethods: []uint8{0}, // null compression
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},                  // 0
			&utls.ExtendedMasterSecretExtension{},  // 23
			&utls.RenegotiationInfoExtension{},     // 65281
			&utls.SupportedCurvesExtension{ // 10
				Curves: []utls.CurveID{
					utls.X25519,    // 29
					utls.CurveP256, // 23
					utls.CurveP384, // 24
				},
			},
			&utls.SupportedPointsExtension{ // 11
				SupportedPoints: []byte{0}, // uncompressed
			},
			&utls.SessionTicketExtension{}, // 35
			&utls.SignatureAlgorithmsExtension{ // 13
				SupportedSignatureAlgorithms: []utls.SignatureScheme{
					utls.ECDSAWithP256AndSHA256,
					utls.PSSWithSHA256,
					utls.PKCS1WithSHA256,
					utls.ECDSAWithP384AndSHA384,
					utls.PSSWithSHA384,
					utls.PKCS1WithSHA384,
					utls.PSSWithSHA512,
					utls.PKCS1WithSHA512,
				},
			},
			&utls.KeyShareExtension{ // 51
				KeyShares: []utls.KeyShare{
					{Group: utls.X25519},
				},
			},
			&utls.PSKKeyExchangeModesExtension{ // 45
				Modes: []uint8{utls.PskModeDHE},
			},
			&utls.SupportedVersionsExtension{ // 43
				Versions: []uint16{utls.VersionTLS13, utls.VersionTLS12},
			},
		},
	}
}

// fundaHeaders generates headers matching the Funda Android app traffic.
// No ALPN extension in the JA3 → connection is HTTP/1.1, so header order
// is best-effort (Go's map-based http.Header doesn't guarantee it).
func fundaHeaders() http.Header {
	traceID := strconv.FormatInt(rand.Int63n(9e18)+1e18, 10)
	parentID := strconv.FormatInt(rand.Int63n(9e15)+1e15, 16)
	tid := strconv.FormatInt(time.Now().Unix(), 16) + "00000000"

	return http.Header{
		"User-Agent":                  {"Dart/3.9 (dart:io)"},
		"X-Datadog-Sampling-Priority": {"0"},
		"X-Datadog-Origin":            {"rum"},
		"Tracestate":                  {fmt.Sprintf("dd=s:0;o:rum;p:%s", parentID)},
		"Accept-Encoding":             {"gzip"},
		"X-Datadog-Parent-Id":         {traceID},
		"X-Funda-App-Platform":        {"android"},
		"Content-Type":                {"application/json"},
		"Traceparent":                 {fmt.Sprintf("00-%s%s-%s-00", tid, traceID[:16], parentID)},
	}
}

func main() {
	spec := fundaSpec()

	transport := &http.Transport{
		// We set Accept-Encoding manually, so disable Go's automatic handling.
		DisableCompression: true,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}

			tcpConn, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}

			tlsConn := utls.UClient(tcpConn, &utls.Config{ServerName: host}, utls.HelloCustom)
			if err := tlsConn.ApplyPreset(spec); err != nil {
				tcpConn.Close()
				return nil, err
			}
			if err := tlsConn.Handshake(); err != nil {
				tcpConn.Close()
				return nil, err
			}

			return tlsConn, nil
		},
	}

	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}

	req, err := http.NewRequest(http.MethodGet, testURL, nil)
	if err != nil {
		log.Fatal(err)
	}
	req.Header = fundaHeaders()

	resp, err := client.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()

	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			log.Fatal("gzip: ", err)
		}
		defer gr.Close()
		reader = gr
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Status: %d\n", resp.StatusCode)
	if len(body) > 500 {
		fmt.Printf("Body (%d bytes):\n%s...\n", len(body), body[:500])
	} else {
		fmt.Printf("Body (%d bytes):\n%s\n", len(body), body)
	}
}
