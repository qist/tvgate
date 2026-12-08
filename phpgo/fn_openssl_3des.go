package phpgo

import (
	"crypto/cipher"
	"crypto/des"
	"fmt"
)

// tripleDES2Key 归一化两密钥 3DES（des-ede*）密钥：OpenSSL 取前 16 字节
// （K1||K2），第三段用 K1 补齐成 24 字节交给 crypto/des。
func tripleDES2Key(key []byte) ([]byte, error) {
	if len(key) == 8 {
		// OpenSSL 对不足 16 字节的 des-ede 密钥按零补齐（K2 全 0），K3=K1
		k := make([]byte, 24)
		copy(k, key)
		copy(k[16:], key)
		return k, nil
	}
	if len(key) < 16 {
		return nil, fmt.Errorf("openssl: des-ede 密钥长度至少为 16 字节，实际 %d", len(key))
	}
	k := make([]byte, 24)
	copy(k, key[:16])
	copy(k[16:], key[:8])
	return k, nil
}

// tripleDES3Key 归一化三密钥 3DES（des-ede3*）密钥：要求 24 字节；
// 16 字节时按 K1||K2||K1 补齐（兼容部分客户端）。
func tripleDES3Key(key []byte) ([]byte, error) {
	switch len(key) {
	case 24:
		return key, nil
	case 16:
		k := make([]byte, 24)
		copy(k, key)
		copy(k[16:], key[:8])
		return k, nil
	case 8:
		return tripleDES2Key(key)
	default:
		return nil, fmt.Errorf("openssl: des-ede3 密钥长度必须为 24 字节，实际 %d", len(key))
	}
}

// opensslTripleDESECB 实现 3DES ECB 模式加解密
// PHP 的 des-ede3 使用 24 字节密钥，ECB 模式，PKCS7 填充
func opensslTripleDESECB(a []Value, data, key []byte, encrypt bool) (Value, error) {
	if len(key) != 24 {
		return NewString(""), fmt.Errorf("openssl: des-ede3 密钥长度必须为 24 字节，实际 %d", len(key))
	}
	block, err := des.NewTripleDESCipher(key)
	if err != nil {
		return NewString(""), err
	}
	blockSize := block.BlockSize() // 8

	if encrypt {
		// PKCS7 填充
		pad := blockSize - len(data)%blockSize
		padded := make([]byte, len(data)+pad)
		copy(padded, data)
		for i := len(data); i < len(padded); i++ {
			padded[i] = byte(pad)
		}
		// ECB 加密
		encrypted := make([]byte, len(padded))
		for i := 0; i < len(padded); i += blockSize {
			block.Encrypt(encrypted[i:i+blockSize], padded[i:i+blockSize])
		}
		return NewString(string(encrypted)), nil
	}

	// 解密
	if len(data)%blockSize != 0 {
		return NewString(""), fmt.Errorf("openssl: des-ede3 解密数据长度不是 %d 的倍数", blockSize)
	}
	decrypted := make([]byte, len(data))
	for i := 0; i < len(data); i += blockSize {
		block.Decrypt(decrypted[i:i+blockSize], data[i:i+blockSize])
	}
	// 去除 PKCS7 填充
	if len(decrypted) > 0 {
		pad := int(decrypted[len(decrypted)-1])
		if pad > 0 && pad <= blockSize {
			decrypted = decrypted[:len(decrypted)-pad]
		}
	}
	return NewString(string(decrypted)), nil
}

// opensslTripleDESCBC 实现 3DES CBC 模式加解密
func opensslTripleDESCBC(a []Value, data, key, iv []byte, encrypt bool) (Value, error) {
	if len(key) != 24 {
		return NewString(""), fmt.Errorf("openssl: des-ede3-cbc 密钥长度必须为 24 字节，实际 %d", len(key))
	}
	block, err := des.NewTripleDESCipher(key)
	if err != nil {
		return NewString(""), err
	}
	blockSize := block.BlockSize() // 8

	if len(iv) == 0 {
		iv = make([]byte, blockSize)
	} else if len(iv) < blockSize {
		padded := make([]byte, blockSize)
		copy(padded, iv)
		iv = padded
	} else if len(iv) > blockSize {
		iv = iv[:blockSize]
	}

	if encrypt {
		// PKCS7 填充
		pad := blockSize - len(data)%blockSize
		padded := make([]byte, len(data)+pad)
		copy(padded, data)
		for i := len(data); i < len(padded); i++ {
			padded[i] = byte(pad)
		}
		encrypted := make([]byte, len(padded))
		mode := cipher.NewCBCEncrypter(block, iv)
		mode.CryptBlocks(encrypted, padded)
		return NewString(string(encrypted)), nil
	}

	// 解密
	if len(data)%blockSize != 0 {
		return NewString(""), fmt.Errorf("openssl: des-ede3-cbc 解密数据长度不是 %d 的倍数", blockSize)
	}
	decrypted := make([]byte, len(data))
	mode := cipher.NewCBCDecrypter(block, iv)
	mode.CryptBlocks(decrypted, data)
	// 去除 PKCS7 填充
	if len(decrypted) > 0 {
		pad := int(decrypted[len(decrypted)-1])
		if pad > 0 && pad <= blockSize {
			decrypted = decrypted[:len(decrypted)-pad]
		}
	}
	return NewString(string(decrypted)), nil
}
