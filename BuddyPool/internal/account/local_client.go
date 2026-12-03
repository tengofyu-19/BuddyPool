package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nicegui/buddypool/internal/models"
)

// WorkBuddyNodeScript is executed inside WorkBuddy.exe (Node mode) via stdin to securely extract credentials.
const WorkBuddyNodeScript = `
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');

try {
    const localAppData = process.env.LOCALAPPDATA;
    const authDir = path.join(localAppData, 'CodeBuddyExtension', 'Data', 'Public', 'auth');
    if (!fs.existsSync(authDir)) {
        process.stdout.write(JSON.stringify({ success: false, error: "NO_AUTH_FILE" }));
        process.exit(0);
    }

    const files = fs.readdirSync(authDir).filter(f => f.startsWith('workbuddy-desktop') && f.endsWith('.info'));
    if (files.length === 0) {
        process.stdout.write(JSON.stringify({ success: false, error: "NO_AUTH_FILE" }));
        process.exit(0);
    }

    const p = JSON.parse(process._linkedBinding('electron_browser_workbuddy_storage').loggerGet());
    const derivedKey = crypto.createHash('sha256').update(p.atRestSecretKey, 'utf8').digest();
    const keyId = crypto.createHash('sha256').update(derivedKey).digest('hex').substring(0, 16);

    function aad() {
        const parts = [Buffer.from("WB-AAD\0\x01", 'binary')];
        for (const val of ["WBEV1", "sym-v1"]) {
            const b = Buffer.from(val, 'utf8');
            const len = Buffer.alloc(4);
            len.writeUInt32BE(b.length, 0);
            parts.push(len, b);
        }
        const one = Buffer.alloc(4);
        one.writeUInt32BE(1, 0);
        parts.push(one);
        const kidB = Buffer.from(keyId, 'utf8');
        const kLen = Buffer.alloc(4);
        kLen.writeUInt32BE(kidB.length, 0);
        parts.push(kLen, kidB);
        parts.push(Buffer.from([2, 0, 0]));
        return Buffer.concat(parts);
    }

    function decryptField(obj) {
        if (!obj || obj.$wbEncrypted !== 1 || !obj.envelope) return (typeof obj === 'string') ? obj : "";
        const env = JSON.parse(Buffer.from(obj.envelope, 'base64').toString('utf8'));
        const nonce = Buffer.from(env.nonce, 'base64');
        const tag = Buffer.from(env.authTag, 'base64');
        const cipherText = Buffer.from(env.ciphertext, 'base64');
        const decipher = crypto.createDecipheriv('aes-256-gcm', derivedKey, nonce);
        decipher.setAAD(aad());
        decipher.setAuthTag(tag);
        let dec = decipher.update(cipherText, null, 'utf8');
        dec += decipher.final('utf8');
        return dec;
    }

    const accounts = [];
    for (const f of files) {
        const fullPath = path.join(authDir, f);
        if (fs.existsSync(fullPath + '.logged-out')) continue;
        try {
            const raw = fs.readFileSync(fullPath, 'utf8');
            const doc = JSON.parse(raw);
            const uid = doc.account?.uid || "";
            const nickname = decryptField(doc.account?.nickname) || doc.account?.nickname || "";
            const phone = decryptField(doc.account?.phoneNumber) || "";
            const token = decryptField(doc.auth?.accessToken);
            const refresh = decryptField(doc.auth?.refreshToken);
            const domain = doc.auth?.domain || doc.account?.domain || (f.includes('-ai') ? 'www.workbuddy.ai' : 'www.workbuddy.cn');
            if (token && uid) {
                if (!accounts.some(a => a.uid === uid)) {
                    accounts.push({
                        uid: uid,
                        nickname: nickname || phone || uid.substring(0, 8),
                        accessToken: token,
                        refreshToken: refresh,
                        domain: domain
                    });
                }
            }
        } catch(e) {}
    }

    if (accounts.length === 0) {
        process.stdout.write(JSON.stringify({ success: false, error: "NO_ACTIVE_ACCOUNTS" }));
        process.exit(0);
    }

    process.stdout.write(JSON.stringify({
        success: true,
        accounts: accounts
    }));
} catch (e) {
    process.stdout.write(JSON.stringify({ success: false, error: e.message }));
    process.exit(0);
}
`

// FindWorkBuddyExe detects the installed WorkBuddy executable on Windows.
func FindWorkBuddyExe() string {
	candidates := []string{
		`C:\Program Files\WorkBuddy\WorkBuddy.exe`,
		`C:\Program Files (x86)\WorkBuddy\WorkBuddy.exe`,
	}
	if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		candidates = append(candidates,
			filepath.Join(localAppData, "Programs", "WorkBuddy", "WorkBuddy.exe"),
			filepath.Join(localAppData, "WorkBuddy", "WorkBuddy.exe"),
		)
	}

	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// FindWorkBuddyAuthFile detects the shared desktop auth file.
func FindWorkBuddyAuthFile() string {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		return ""
	}
	p := filepath.Join(localAppData, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info")
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	return ""
}

type ExtractedAccount struct {
	UID          string `json:"uid"`
	Nickname     string `json:"nickname"`
	Domain       string `json:"domain"`
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
}

// DetectAndImportAllLocalWorkBuddy scans all auth profiles and imports every active account found.
func DetectAndImportAllLocalWorkBuddy(ctx context.Context, accMgr *Manager) ([]*models.Account, error) {
	exePath := FindWorkBuddyExe()
	if exePath == "" {
		return nil, errors.New("未检测到本机安装的 WorkBuddy 客户端（默认路径: C:\\Program Files\\WorkBuddy\\WorkBuddy.exe）")
	}

	authFile := FindWorkBuddyAuthFile()
	if authFile == "" {
		return nil, errors.New("未找到 WorkBuddy 客户端授权信息，请确保已启动并登录过 WorkBuddy")
	}

	// Run WorkBuddy.exe in Node mode via stdin
	ctxTimeout, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctxTimeout, exePath, "-")
	cmd.Env = append(os.Environ(), "ELECTRON_RUN_AS_NODE=1")

	var stdout, stderr bytes.Buffer
	cmd.Stdin = strings.NewReader(WorkBuddyNodeScript)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("读取 WorkBuddy 凭据失败 (code %v): %s %w", cmd.ProcessState.ExitCode(), stderr.String(), err)
	}

	var res struct {
		Success  bool               `json:"success"`
		Error    string             `json:"error"`
		Accounts []ExtractedAccount `json:"accounts"`
	}

	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return nil, fmt.Errorf("解析客户端返回数据失败: %w, output: %s", err, stdout.String())
	}

	if !res.Success {
		if res.Error == "LOGGED_OUT" || res.Error == "NO_ACTIVE_ACCOUNTS" {
			return nil, errors.New("本机 WorkBuddy 客户端当前未登录或处于登出状态，请先在客户端登录")
		}
		if res.Error == "NO_AUTH_FILE" {
			return nil, errors.New("未找到客户端登录数据")
		}
		return nil, fmt.Errorf("读取客户端凭据失败: %s", res.Error)
	}

	if len(res.Accounts) == 0 {
		return nil, errors.New("客户端授权信息中未包含有效的访问令牌")
	}

	var importedList []*models.Account
	for _, a := range res.Accounts {
		name := a.Nickname
		if name == "" {
			name = "WorkBuddy客户端-" + a.UID[:8]
		}

		domain := a.Domain
		if domain == "" {
			domain = "www.workbuddy.cn"
		}
		region := "cn"
		verName := "国内版"
		if strings.Contains(domain, ".ai") || strings.Contains(domain, ".com") || strings.Contains(domain, ".ca") || strings.Contains(name, "@") {
			region = "intl"
			verName = "国际版"
		}

		acc, err := accMgr.ImportAccount(&ImportPayload{
			Name:         name,
			Type:         "personal",
			Region:       region,
			Domain:       domain,
			AccessToken:  a.AccessToken,
			RefreshToken: a.RefreshToken,
			UpstreamUID:  a.UID,
			Notes:        fmt.Sprintf("从本机客户端导入 (%s · %s)", verName, domain),
			AdapterName:  "workbuddy",
		})
		if err == nil && acc != nil {
			importedList = append(importedList, acc)
		}
	}

	if len(importedList) == 0 {
		return nil, errors.New("未能成功导入任何账号")
	}

	return importedList, nil
}

// DetectAndImportLocalWorkBuddy extracts credentials from the local desktop client and imports into the manager.
func DetectAndImportLocalWorkBuddy(ctx context.Context, accMgr *Manager) (*models.Account, error) {
	accs, err := DetectAndImportAllLocalWorkBuddy(ctx, accMgr)
	if err != nil {
		return nil, err
	}
	return accs[0], nil
}
