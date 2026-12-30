package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/provider"
)

// Stand in for app-server on stdio. The test controls when the remote
// approval arrives. Neither path sends the displayed code back to Core.
const fakeCodex = `#!/usr/bin/env node
const fs = require('node:fs')
if (process.argv[2] === '--version') {
  console.log('codex-cli ` + provider.CodexVersion + `')
  process.exit()
}
const features = {hooks:false, multi_agent_v2:{enabled:false,disable_native_tools:true}}
const file = fs.readFileSync(process.env.CODEX_HOME+'/config.toml','utf8')
for (const [,name] of file.matchAll(/^features\.(\w+) = false$/gm)) features[name] = false
const send = data => console.log(JSON.stringify(data))
let account = null
require('node:readline').createInterface({input:process.stdin}).on('line', line => {
  const {id,method,params} = JSON.parse(line)
  const reply = result => send({id,result})
  switch(method) {
  case 'initialize': return reply({})
  case 'initialized': return
  case 'config/read': return reply({config:{web_search:'disabled',features,
    include_apps_instructions:false,include_permissions_instructions:false,
    include_collaboration_mode_instructions:false,include_environment_context:false,
    skills:{include_instructions:false}}})
  case 'account/read': return reply({account})
  case 'account/login/start':
    const type = params.type
    const loginId = 'private'
    const url = 'https://auth.openai.com/'
    if (type === 'chatgptDeviceCode') reply({loginId,type,verificationUrl:url+'device',userCode:'TEST'})
    else if (type === 'chatgpt') reply({loginId,type,authUrl:url+'browser'})
    else process.exit(1)
    const approval = __dirname+'/approved'
    const watcher = fs.watch(__dirname,complete)
    function complete() {
      if (account || !fs.existsSync(approval)) return
      watcher.close()
      account = {type:'chatgpt',email:'fixture@example.invalid'}
      send({method:'account/login/completed',params:{loginId,success:true}})
    }
    return complete()
  default: process.exit(1)
  }
})
`

func TestCodexLogin(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("stand-in app-server needs Node")
	}
	for _, tc := range []struct {
		flow               api.AccountFlow
		body, suffix, code string
	}{
		{api.DeviceFlow, `{"provider":"codex"}`, "device", "TEST"},
		{api.BrowserFlow, `{"provider":"codex","flow":"browser"}`, "browser", ""},
	} {
		t.Run(string(tc.flow), func(t *testing.T) {
			f := accountServer(t)
			dir := filepath.Join(f.providers, "codex")
			check(t, os.Mkdir(dir, 0700))
			check(t, os.WriteFile(filepath.Join(dir, "codex"), []byte(fakeCodex), 0700))
			f.call("one", "POST", "account-logins", `{"provider":"codex","flow":"code"}`, 400, nil)
			f.call("one", "POST", "account-logins", tc.body, 204, nil)
			login := f.wait(api.AccountWaiting).Login
			if login.Flow != tc.flow || login.UserCode != tc.code || login.URL != "https://auth.openai.com/"+tc.suffix || login.ID == "private" {
				t.Fatal("wrong Codex challenge")
			}
			f.call("one", "POST", "account-logins/"+login.ID, `{"code":"test"}`, 409, nil)
			check(t, os.WriteFile(filepath.Join(dir, "approved"), nil, 0600))
			out := f.wait("")
			if len(out.Accounts) != 1 || out.Accounts[0].Name != "ChatGPT" || out.Accounts[0].State != api.Connected {
				t.Fatal("missing Codex login")
			}
		})
	}
}
