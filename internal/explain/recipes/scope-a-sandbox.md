# Scope a sandbox for a profile

The default sandbox protects SSH keys, cloud credentials, and browser
profiles. Add narrow extra paths in `~/.config/aide/profiles/<name>.yaml`
rather than disabling it.

## Add writable or readable paths (`~/.config/aide/profiles/work.yaml`)

    sandbox:
      writable_extra: ["~/work/cache"]
      readable_extra: ["/opt/work-tools"]

## Deny additional paths (`~/.config/aide/profiles/work.yaml`)

    sandbox:
      denied_extra: ["~/.ssh"]

## Use a named sandbox profile (`~/.config/aide/profiles/work.yaml`)

    sandbox: strict       # profile defined under sandboxes: in ~/.config/aide/sandbox.yaml

## Disable the sandbox (not recommended) (`~/.config/aide/profiles/work.yaml`)

    sandbox: false
