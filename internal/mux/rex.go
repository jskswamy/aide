package mux

import (
	"fmt"
	"strings"

	"github.com/jskswamy/aide/internal/config"
)

// RexAideLua returns the generated ~/.config/rex/aide.lua module integrating
// aide's OSC 7577 resume trust rule and native Rex UI actions with zero default keybindings.
func RexAideLua() string {
	return RexAideLuaWithConfig(nil)
}

// RexAideLuaWithConfig returns the generated ~/.config/rex/aide.lua module
// configured from cfg (resume trust, Command Palette actions, and optional prefix/keys).
func RexAideLuaWithConfig(cfg *config.MuxIntegrationConfig) string {
	enableResume := cfg == nil || cfg.Resume == nil || *cfg.Resume
	enableActions := cfg == nil || cfg.Actions == nil || *cfg.Actions
	bindings, _ := ResolveMuxKeyBindings(MuxRex, cfg)

	var sb strings.Builder
	sb.WriteString(rexAideLuaHeader)
	if enableResume {
		sb.WriteString(rexAideLuaResumeBlock)
	}
	if enableActions {
		sb.WriteString(rexAideLuaActionsBlock)
		sb.WriteString(renderRexDefaultKeys(bindings))
		sb.WriteString(rexAideLuaBindLoop)
	}
	sb.WriteString("end\n\nreturn M\n")
	return sb.String()
}

func renderRexDefaultKeys(bindings map[string]string) string {
	order := []struct {
		cfgKey    string
		rexAction string
	}{
		{"capabilities", "aide_capabilities"},
		{"sandbox", "aide_sandbox"},
		{"gateway", "aide_gateway"},
		{"harness", "aide_harness"},
		{"diagnostics", "aide_diagnostics"},
		{"info", "aide_status"},
		{"reload", "aide_reload"},
		{"menu", "aide_menu"},
	}
	var lines []string
	for _, item := range order {
		if seq, ok := bindings[item.cfgKey]; ok && seq != "" {
			lines = append(lines, fmt.Sprintf("      %s = %q,", item.rexAction, seq))
		}
	}
	if len(lines) == 0 {
		return "    local default_keys = {}\n"
	}
	return "    local default_keys = {\n" + strings.Join(lines, "\n") + "\n    }\n"
}

const rexAideLuaHeader = `-- Managed by aide mux rex install.
-- Wire into ~/.config/rex/init.lua (or $REX_CONFIG) via: aide mux rex install --wire

local M = {}

local function trim(s)
  if type(s) ~= "string" then
    return ""
  end
  return (s:gsub("^%s+", ""):gsub("%s+$", ""))
end

local function split_csv(s)
  local out = {}
  if type(s) ~= "string" then
    return out
  end
  for item in s:gmatch("[^,]+") do
    local t = trim(item)
    if t ~= "" then
      table.insert(out, t)
    end
  end
  return out
end

local function bridge_key_path()
  local state_home = os.getenv("XDG_STATE_HOME")
  if state_home == nil or state_home == "" or state_home:sub(1, 1) ~= "/" then
    local home = os.getenv("HOME") or ""
    state_home = home .. "/.local/state"
  end
  return state_home .. "/aide/ui-bridge.key"
end

local function read_bridge_key()
  local path = bridge_key_path()
  local f, err = io.open(path, "r")
  if not f then
    return nil, "failed to open " .. path .. ": " .. tostring(err)
  end
  local content = f:read("*a")
  f:close()
  content = trim(content)
  if content == "" then
    return nil, "bridge key file is empty: " .. path
  end
  return content, nil
end

local function find_aide_bin()
  local home = os.getenv("HOME") or ""
  local user = os.getenv("USER") or ""
  local candidates = {
    home .. "/go/bin/aide",
    home .. "/.local/bin/aide",
    "/etc/profiles/per-user/" .. user .. "/bin/aide",
    home .. "/.nix-profile/bin/aide",
    "/run/current-system/sw/bin/aide",
    "/opt/homebrew/bin/aide",
    "/usr/local/bin/aide",
  }
  for _, p in ipairs(candidates) do
    local f = io.open(p, "r")
    if f then
      f:close()
      return p
    end
  end
  return "aide"
end

local function exec_command(argv, opts)
  local res, err
  if opts ~= nil then
    res, err = rex.exec(argv, opts)
  else
    res, err = rex.exec(argv)
  end
  if type(res) == "table" then
    local ok = res.ok
    if ok == nil and res.code ~= nil then
      ok = (res.code == 0)
    end
    if ok == nil and res.status ~= nil then
      ok = (res.status == 0)
    end
    if ok == false then
      return nil, tostring(res.stderr or res.error or ("exit " .. tostring(res.code or res.status or 1)))
    end
    return tostring(res.stdout or ""), nil
  end
  if res == nil then
    return nil, tostring(err or "rex.exec failed")
  end
  return tostring(res), nil
end

local function resolve_focused_block_id(ctx)
  if type(ctx) == "table" and type(ctx.block_id) == "string" and ctx.block_id ~= "" then
    return ctx.block_id
  end
  if rex.session and rex.session.view then
    local ok, view = pcall(rex.session.view, {})
    if ok and type(view) == "table" and type(view.windows) == "table" then
      local active_win = nil
      for _, w in ipairs(view.windows) do
        if w.window_id == view.active_window_id then
          active_win = w
          break
        end
      end
      active_win = active_win or view.windows[1]
      if type(active_win) == "table" and type(active_win.focused_block_id) == "string" then
        return active_win.focused_block_id
      end
    end
  end
  return ""
end

local function extract_proc_pid_and_cwd(proc)
  if type(proc) ~= "table" then
    return nil, nil
  end
  local pid = nil
  local cwd = nil
  if type(proc.foreground) == "table" then
    if proc.foreground.pid then
      pid = proc.foreground.pid
    end
    if type(proc.foreground.cwd) == "string" and proc.foreground.cwd ~= "" then
      cwd = proc.foreground.cwd
    end
  end
  if type(proc.ancestors) == "table" then
    for _, anc in ipairs(proc.ancestors) do
      if type(anc) == "table" then
        if anc.name == "aide" and anc.pid then
          pid = anc.pid
        end
        if not cwd and type(anc.cwd) == "string" and anc.cwd ~= "" then
          cwd = anc.cwd
        end
      end
    end
  end
  if not pid and proc.pid then
    pid = proc.pid
  end
  return pid, cwd
end

local function resolve_target_args(ctx)
  local block_id = resolve_focused_block_id(ctx)
  if block_id ~= "" then
    return { "--rex-block", block_id }, block_id
  end
  return {}, ""
end

local function inspect_session(ctx)
  local aide_bin = find_aide_bin()
  local target_args, block_id = resolve_target_args(ctx)
  local argv = { aide_bin, "session", "inspect" }
  for _, a in ipairs(target_args) do
    table.insert(argv, a)
  end
  table.insert(argv, "--format")
  table.insert(argv, "json")

  local out, err = exec_command(argv)
  if (not out or err) and block_id ~= "" and rex.block and rex.block.call then
    local ok, proc = pcall(rex.block.call, "com.superlogical.terminal", "process", { block_id = block_id })
    if ok and type(proc) == "table" then
      local pid, cwd = extract_proc_pid_and_cwd(proc)
      if pid then
        target_args = { "--pid", tostring(pid) }
        out, err = exec_command({ aide_bin, "session", "inspect", "--pid", tostring(pid), "--format", "json" })
      end
      if (not out or err) and cwd and cwd ~= "" then
        target_args = { "--cwd", tostring(cwd) }
        out, err = exec_command({ aide_bin, "session", "inspect", "--cwd", tostring(cwd), "--format", "json" })
      end
    end
  end
  if not out then
    return nil, target_args, err
  end
  local ok, data = pcall(rex.json.decode, out)
  if not ok or type(data) ~= "table" then
    return nil, target_args, "invalid inspect JSON"
  end
  return data, target_args, nil
end

local function apply_session(target_args, change_args)
  local key, kerr = read_bridge_key()
  if not key then
    if rex.log then
      rex.log("error", kerr)
    end
    return
  end

  local argv = { find_aide_bin(), "session", "apply" }
  for _, a in ipairs(target_args) do
    table.insert(argv, a)
  end
  for _, a in ipairs(change_args) do
    table.insert(argv, a)
  end
  table.insert(argv, "--ui-bridge-stdin")
  table.insert(argv, "--quiet")
  table.insert(argv, "--format")
  table.insert(argv, "json")

  local _, aerr = exec_command(argv, { stdin = key })
  if aerr and rex.log then
    rex.log("error", "aide session apply failed: " .. tostring(aerr))
  end
end

local function apply_with_confirmation(target_args, change_args, summary, require_confirm)
  if M.confirm or require_confirm then
    local meta_desc = summary or "Apply changes"
    local choice = rex.ui.pick({
      title = meta_desc,
      items = {
        { id = "confirm", title = "Confirm & Restart (" .. meta_desc .. ")", icon = "terminal" },
        { id = "cancel", title = "Cancel" },
      },
    })
    local selected = type(choice) == "table" and (choice.id or choice.value) or choice
    if selected ~= "confirm" then
      return
    end
  end

  apply_session(target_args, change_args)
end

local function pick_scope()
  local choice = rex.ui.pick({
    title = "Save scope",
    items = {
      { id = "session", title = "This session only (Default)", subtitle = "Temporary for this pane; resets when session exits", icon = "terminal" },
      { id = "project", title = "Save to project (.aide.yaml)", subtitle = "Remember for this repository", icon = "folder" },
      { id = "global", title = "Save to global config", subtitle = "Remember in ~/.config/aide/config.yaml", icon = "globe" },
    },
  })
  local picked = type(choice) == "table" and (choice.id or choice.value) or choice
  if picked == "global" then
    return "profile"
  end
  return picked
end

function M.setup(opts)
  opts = type(opts) == "table" and opts or {}
  M.confirm = (opts.confirm == true)
`

const rexAideLuaResumeBlock = `
  rex.set("resume.trust.aide", {
    command = { "aide", "--resume", rex.match.uuid },
    flags = {
      ["--with"] = { "keep", values = 1 },
      ["--without"] = { "keep", values = 1 },
      ["--variant"] = { "keep", values = 1 },
      ["--profile"] = { "keep", values = 1 },
      ["--context"] = { "keep", values = 1 },
      ["--agent"] = { "keep", values = 1 },
      ["--gateway"] = { "keep", values = 1 },
      ["--auth"] = { "keep", values = 1 },
      ["--auto-approve"] = "keep",
      ["--no-auto-approve"] = "keep",
      ["--yolo"] = "keep",
      ["--no-yolo"] = "keep",
      ["--clean-env"] = "keep",
      ["--unrestricted-network"] = "keep",
      ["-N"] = "keep",
      ["--ignore-project-config"] = "keep",
    },
  })
`

const rexAideLuaActionsBlock = `
  local function register_action(name, alias, title, fn)
    rex.action({ name = name, title = title, run = fn })
    if alias and alias ~= "" then
      rex.action({ name = alias, title = title, run = fn })
    end
  end

  register_action("aide_capabilities", "aide_permissions", "Aide: Manage Capabilities...", function(ctx)
    local data, target_args, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end

    local active_set = {}
    local effective = type(data.effective) == "table" and data.effective or {}
    for _, c in ipairs(effective.active_caps or {}) do
      if type(c) == "table" and c.name then
        active_set[c.name] = true
      end
    end

    local harness = (type(data.meta) == "table" and data.meta.harness) or "agent"
    local items = {}
    local suggested_seen = {}
    for _, c in ipairs(effective.suggested_caps or {}) do
      if type(c) == "table" and c.name and not active_set[c.name] and not suggested_seen[c.name] then
        suggested_seen[c.name] = true
        table.insert(items, {
          id = c.name,
          title = c.name,
          subtitle = c.description or c.detection_hint,
          detail = "suggested",
          icon = "star",
          selected = false,
        })
      end
    end

    local available = type(data.available) == "table" and data.available or {}
    for _, c in ipairs(available.capabilities or {}) do
      if type(c) == "table" and c.name and not suggested_seen[c.name] then
        if active_set[c.name] then
          table.insert(items, {
            id = c.name,
            title = c.name,
            subtitle = c.description,
            detail = "active",
            icon = "package",
            selected = true,
          })
        else
          table.insert(items, {
            id = c.name,
            title = c.name,
            subtitle = c.description,
            icon = "package",
            selected = false,
          })
        end
      end
    end

    local picked = rex.ui.pick({
      title = "Manage capabilities (" .. harness .. ")",
      placeholder = "Filter capabilities",
      multiple = true,
      confirm = "Apply capabilities",
      items = items,
    })
    if type(picked) ~= "table" then
      return
    end

    local is_legacy_delta = false
    for _, entry in ipairs(picked) do
      local val = type(entry) == "table" and (entry.id or entry.value) or entry
      if type(val) == "string" and (val:sub(1, 1) == "+" or val:sub(1, 1) == "-") then
        is_legacy_delta = true
        break
      end
    end

    local with_caps = {}
    local without_caps = {}
    if is_legacy_delta then
      for _, entry in ipairs(picked) do
        local val = type(entry) == "table" and (entry.id or entry.value) or entry
        if type(val) == "string" then
          if val:sub(1, 1) == "+" then
            table.insert(with_caps, val:sub(2))
          elseif val:sub(1, 1) == "-" then
            table.insert(without_caps, val:sub(2))
          end
        end
      end
    else
      local picked_set = {}
      for _, entry in ipairs(picked) do
        local val = type(entry) == "table" and (entry.id or entry.value) or entry
        if type(val) == "string" and val ~= "" then
          picked_set[val] = true
        end
      end
      for _, item in ipairs(items) do
        if picked_set[item.id] and not active_set[item.id] then
          table.insert(with_caps, item.id)
        elseif active_set[item.id] and not picked_set[item.id] then
          table.insert(without_caps, item.id)
        end
      end
    end
    if #with_caps == 0 and #without_caps == 0 then
      return
    end

    local scope = pick_scope()
    if not scope then
      return
    end

    local change_args = { "--scope", scope }
    local summary_parts = {}
    if #with_caps > 0 then
      table.insert(change_args, "--with")
      table.insert(change_args, table.concat(with_caps, ","))
      table.insert(summary_parts, "+" .. table.concat(with_caps, ",+"))
    end
    if #without_caps > 0 then
      table.insert(change_args, "--without")
      table.insert(change_args, table.concat(without_caps, ","))
      table.insert(summary_parts, "-" .. table.concat(without_caps, ",-"))
    end

    apply_with_confirmation(target_args, change_args, harness .. " (" .. table.concat(summary_parts, " ") .. ")")
  end)

  register_action("aide_sandbox", "aide_allow_path", "Aide: Sandbox & Allow Directory...", function(ctx)
    local data, target_args, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end

    local raw_path = rex.ui.input({
      title = "Directory or file path to allow",
      placeholder = "~/workspace/other-repo",
      confirm = "Continue",
    })
    local path = trim(raw_path)
    if path == "" then
      return
    end

    local mode_choice = rex.ui.pick({
      title = "Access mode for " .. path,
      items = {
        { id = "read", title = "Read-only", icon = "folder" },
        { id = "write", title = "Read-write", icon = "folder" },
      },
    })
    local mode = type(mode_choice) == "table" and (mode_choice.id or mode_choice.value) or mode_choice
    if mode ~= "read" and mode ~= "write" then
      return
    end

    local scope = pick_scope()
    if not scope then
      return
    end

    local flag = mode == "write" and "--allow-write" or "--allow-read"
    local change_args = { flag, path, "--scope", scope }
    local harness = (type(data.meta) == "table" and data.meta.harness) or "agent"
    apply_with_confirmation(target_args, change_args, harness .. " (" .. mode .. ": " .. path .. ")")
  end)

  register_action("aide_gateway", "aide_runtime", "Aide: Switch Gateway / Network / Auto-Approve...", function(ctx)
    local data, target_args, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end

    local harness = (type(data.meta) == "table" and data.meta.harness) or "agent"
    local items = {
      { id = "net:outbound", title = "Network: outbound", icon = "globe" },
      { id = "net:unrestricted", title = "Network: unrestricted", icon = "globe" },
      { id = "net:none", title = "Network: none", icon = "globe" },
      { id = "auto:true", title = "Auto-approve: enable", icon = "gear" },
      { id = "auto:false", title = "Auto-approve: disable", icon = "gear" },
    }

    local available = type(data.available) == "table" and data.available or {}
    for _, gw in ipairs(available.gateways or {}) do
      if type(gw) == "table" and gw.name then
        table.insert(items, {
          id = "gw:" .. gw.name,
          title = "Gateway: " .. gw.name,
          detail = gw.active and "active" or nil,
          icon = "server",
        })
      end
    end

    local picked = rex.ui.pick({
      title = "Runtime setting (" .. harness .. ")",
      placeholder = "Filter settings",
      items = items,
    })
    local val = type(picked) == "table" and (picked.id or picked.value) or picked
    if type(val) ~= "string" or val == "" then
      return
    end

    local scope = pick_scope()
    if not scope then
      return
    end

    local change_args = { "--scope", scope }
    local kind, arg = val:match("^([^:]+):(.+)$")
    if kind == "net" then
      table.insert(change_args, "--network")
      table.insert(change_args, arg)
    elseif kind == "auto" then
      table.insert(change_args, "--auto-approve=" .. arg)
    elseif kind == "gw" then
      table.insert(change_args, "--gateway")
      table.insert(change_args, arg)
    else
      return
    end

    apply_with_confirmation(target_args, change_args, harness .. " (" .. val .. ")")
  end)

  register_action("aide_harness", nil, "Aide: Switch Harness...", function(ctx)
    local data, target_args, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end

    local current = (type(data.meta) == "table" and data.meta.harness) or ""
    local available = type(data.available) == "table" and data.available or {}
    local items = {}
    for _, h in ipairs(available.harnesses or {}) do
      if type(h) == "string" and h ~= "" and h ~= current then
        table.insert(items, { id = h, title = h, icon = "terminal" })
      end
    end
    if #items == 0 then
      return
    end

    local picked = rex.ui.pick({
      title = "Switch harness (from " .. (current ~= "" and current or "agent") .. ")",
      placeholder = "Filter harnesses",
      items = items,
    })
    local target = type(picked) == "table" and (picked.id or picked.value) or picked
    if type(target) ~= "string" or target == "" then
      return
    end

    local def_mode = available.default_harness_switch == "fresh" and "fresh" or "transfer"
    local mode_items = {
      { id = "transfer", title = "Transfer conversation" .. (def_mode == "transfer" and " (default)" or ""), icon = "terminal" },
      { id = "fresh", title = "Start fresh conversation" .. (def_mode == "fresh" and " (default)" or ""), icon = "terminal" },
    }
    if def_mode == "fresh" then
      mode_items = { mode_items[2], mode_items[1] }
    end
    local picked_mode = rex.ui.pick({
      title = "Conversation mode (" .. current .. " -> " .. target .. ")",
      items = mode_items,
    })
    local mode = type(picked_mode) == "table" and (picked_mode.id or picked_mode.value) or picked_mode
    if mode ~= "transfer" and mode ~= "fresh" then
      return
    end

    apply_with_confirmation(target_args, { "--agent", target, "--transfer", mode }, current .. " -> " .. target .. " (" .. mode .. ")")
  end)

  register_action("aide_diagnostics", nil, "Aide: Session Diagnostics...", function(ctx)
    local data, _, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end

    local meta = type(data.meta) == "table" and data.meta or {}
    local effective = type(data.effective) == "table" and data.effective or {}
    local harness = effective.harness or meta.harness or "agent"
    local profile = effective.profile or meta.profile or "default"
    local network = effective.network_mode or "outbound"
    local gateway = effective.gateway
    if type(gateway) ~= "string" or gateway == "" then
      gateway = "direct"
    end

    local cap_names = {}
    for _, c in ipairs(effective.active_caps or {}) do
      if type(c) == "table" and c.name then
        table.insert(cap_names, c.name)
      end
    end
    local caps_str = #cap_names > 0 and table.concat(cap_names, ", ") or "none"

    local items = {
      { id = "harness", title = "Harness: " .. tostring(harness), subtitle = "Profile: " .. tostring(profile) .. " | Gateway: " .. tostring(gateway), icon = "terminal" },
      { id = "caps", title = "Capabilities: " .. caps_str, subtitle = "Auto-approve: " .. tostring(effective.auto_approve == true), icon = "package" },
      { id = "network", title = "Network: " .. tostring(network), subtitle = "Sandbox disabled: " .. tostring(effective.sandbox_disabled == true), icon = "globe" },
    }

    local denials = type(data.denials) == "table" and data.denials or {}
    if #denials > 0 then
      for i, d in ipairs(denials) do
        local path = type(d) == "table" and (d.path or d.target or d.detail) or tostring(d)
        table.insert(items, { id = "denial:" .. tostring(i), title = "Recent denial: " .. tostring(path), icon = "star" })
      end
    else
      local sug_names = {}
      for _, c in ipairs(effective.suggested_caps or {}) do
        if type(c) == "table" and c.name then
          table.insert(sug_names, c.name)
        end
      end
      local denial_sub = #sug_names > 0 and ("Suggested capabilities: " .. table.concat(sug_names, ", ")) or "No recent sandbox denials"
      table.insert(items, { id = "denials", title = "Recent denials: 0", subtitle = denial_sub, icon = "folder" })
    end

    rex.ui.pick({
      title = "Session diagnostics (" .. tostring(harness) .. ")",
      placeholder = "Filter diagnostics",
      items = items,
    })
  end)

  register_action("aide_reload", "aide_restart", "Aide: Reload Config & Restart", function(ctx)
    local data, target_args, err = inspect_session(ctx)
    if not data then
      if rex.log then
        rex.log("error", "aide inspect failed: " .. tostring(err))
      end
      return
    end
    apply_session(target_args, {})
  end)

  local function open_modal_in_pane(ctx, tab, section)
    local aide_bin = find_aide_bin()
    local target_args, block_id = resolve_target_args(ctx)
    local function build_open_argv(base_args)
      local argv = { aide_bin, "session", "open" }
      for _, a in ipairs(base_args) do
        table.insert(argv, a)
      end
      if tab and tab ~= "" then
        table.insert(argv, "--tab")
        table.insert(argv, tab)
      end
      if section and section ~= "" then
        table.insert(argv, "--section")
        table.insert(argv, section)
      end
      return argv
    end
    local _, err = exec_command(build_open_argv(target_args))
    if err and block_id ~= "" and rex.block and rex.block.call then
      local ok, proc = pcall(rex.block.call, "com.superlogical.terminal", "process", { block_id = block_id })
      if ok and type(proc) == "table" then
        local pid, cwd = extract_proc_pid_and_cwd(proc)
        if pid then
          _, err = exec_command(build_open_argv({ "--pid", tostring(pid) }))
        end
        if err and cwd and cwd ~= "" then
          _, err = exec_command(build_open_argv({ "--cwd", tostring(cwd) }))
        end
      end
    end
    if err and rex.log then
      rex.log("error", "aide session open failed: " .. tostring(err))
    end
  end

  register_action("aide_menu", nil, "Aide: Session Menu...", function(ctx)
    open_modal_in_pane(ctx, "permissions", "")
  end)

  register_action("aide_status", nil, "Aide: Session Status & Health...", function(ctx)
    open_modal_in_pane(ctx, "status", "")
  end)

  if opts.keys ~= false and rex.bind then
`

const rexAideLuaBindLoop = `    local action_order = {
      "aide_capabilities",
      "aide_sandbox",
      "aide_gateway",
      "aide_harness",
      "aide_diagnostics",
      "aide_status",
      "aide_reload",
      "aide_menu",
      "aide_permissions",
      "aide_allow_path",
      "aide_runtime",
      "aide_restart",
    }
    local alias_of = {
      aide_capabilities = "aide_permissions",
      aide_sandbox = "aide_allow_path",
      aide_gateway = "aide_runtime",
      aide_reload = "aide_restart",
    }
    local overrides = type(opts.keys) == "table" and opts.keys or {}
    for _, action_name in ipairs(action_order) do
      local binding = overrides[action_name]
      if binding == nil then
        local alias = alias_of[action_name]
        if alias and overrides[alias] ~= nil then
          binding = false
        else
          binding = default_keys[action_name]
        end
      end
      if binding ~= false then
        if type(binding) == "string" then
          if binding ~= "" then
            rex.bind(binding, action_name)
          end
        elseif type(binding) == "table" then
          for _, seq in ipairs(binding) do
            if type(seq) == "string" and seq ~= "" then
              rex.bind(seq, action_name)
            end
          end
        end
      end
    end
  end
`
