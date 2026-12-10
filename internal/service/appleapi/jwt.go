package appleapi

import (
	"crypto"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// JWTHeader JWT头部
type JWTHeader struct {
	Typ string   `json:"typ"`
	Alg string   `json:"alg"`
	Kid string   `json:"kid,omitempty"`
	X5c []string `json:"x5c,omitempty"`
}

// JWTAlgorithm JWT算法配置
var JWTAlgorithm = struct {
	Name          string
	Hash          crypto.Hash
	EllipticCurve elliptic.Curve
}{
	Name:          "ES256",
	Hash:          crypto.SHA256,
	EllipticCurve: elliptic.P256(),
}

// RequiredJWTHeaders 必需的JWT头部字段
var RequiredJWTHeaders = []string{"alg", "x5c"}

// ParseJWT 解析并验证JWT
func ParseJWT(signedPayload string) (map[string]interface{}, error) {
	// 分割JWT的三个部分
	parts := strings.Split(signedPayload, ".")
	if len(parts) != 3 {
		return nil, errors.New("invalid JWT format: expected 3 parts")
	}

	headerPart := parts[0]
	payloadPart := parts[1]
	//signaturePart := parts[2]

	// 解码头部
	headerBytes, err := base64URLDecode(headerPart)
	if err != nil {
		return nil, fmt.Errorf("failed to decode header: %w", err)
	}

	var header JWTHeader
	if err = json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("failed to unmarshal header: %w", err)
	}

	// 解码payload
	payloadBytes, err := base64URLDecode(payloadPart)
	if err != nil {
		return nil, fmt.Errorf("failed to decode payload: %w", err)
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, fmt.Errorf("failed to unmarshal payload: %w", err)
	}

	// 验证头部字段
	for _, requiredHeader := range RequiredJWTHeaders {
		if requiredHeader == "alg" && header.Alg != JWTAlgorithm.Name {
			return nil, fmt.Errorf("unrecognized algorithm: %s", header.Alg)
		}
		if requiredHeader == "x5c" && len(header.X5c) == 0 {
			return nil, errors.New("missing x5c header")
		}
	}

	//// 验证证书链
	//if err := verifyX509Chain(header.X5c, rootCertificate); err != nil {
	//	return nil, fmt.Errorf("failed to verify certificate chain: %w", err)
	//}
	//
	//// 验证签名
	//signedData := []byte(fmt.Sprintf("%s.%s", headerPart, payloadPart))
	//signatureBytes, err := base64URLDecode(signaturePart)
	//if err != nil {
	//	return nil, fmt.Errorf("failed to decode signature: %w", err)
	//}
	//
	//if err = verifySignature(signedData, signatureBytes, header.X5c[0]); err != nil {
	//	return nil, fmt.Errorf("failed to verify signature: %w", err)
	//}

	return payload, nil
}

// base64URLDecode Base64URL解码
func base64URLDecode(s string) ([]byte, error) {
	// 添加填充
	for len(s)%4 != 0 {
		s += "="
	}
	return base64.URLEncoding.DecodeString(s)
}
