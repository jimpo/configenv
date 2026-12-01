# Jim's configuration files as a home-manager module. The same files
# `setup.sh` copies, linked into place instead.
#
# Self-contained: `imports = [ ./configenv ]` needs nothing wired. It sets no
# `home.username`, `home.homeDirectory` or `home.stateVersion` — those belong
# to whoever imports it. `README.md` shows an importing `home.nix` and lists
# the options.
{ config, lib, pkgs, ... }:

let
  cfg = config.configenv;

  mattpocockSkills = pkgs.fetchFromGitHub {
    owner = "mattpocock";
    repo = "skills";
    rev = "4ae2317ddb22b046e26455e4f9c9b3aaaf62212d";
    hash = "sha256-3vhd77xfZjKUYJsIwPFevIZPUAzUgZXr0RYj5NQrBwk=";
  };

  ponytailSkills = pkgs.fetchFromGitHub {
    owner = "DietrichGebert";
    repo = "ponytail";
    rev = "96608e078b2d5ea607c5c3b8b5a54d1c1fba6846";
    hash = "sha256-PhPtZbeX2wBp19GtWRy+fV93+fFYZe5S487eXPDl/us=";
  };
in
{
  options.configenv = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = ''
        Whether to install Jim's configuration files. An option rather than a
        conditional import, because `imports` cannot sit inside `mkIf`.
      '';
    };

    desktop.enable = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Whether to add my primary desktop environment on top of the shared
        configs: emacs, Inconsolata, the VSCode keybindings, the base16-shell
        palette, and the rsync filter its backups read. A machine that only
        wants the shared configs - a build box, a dev VM - leaves this off.
      '';
    };

    agentSkills = lib.mkOption {
      type = lib.types.attrsOf lib.types.path;
      default = { };
      example = lib.literalExpression ''
        {
          pdf = "''${pkgs.fetchFromGitHub {
            owner = "anthropics";
            repo = "skills";
            rev = "<commit>";
            hash = lib.fakeHash;
          }}/skills/pdf";
        }
      '';
      description = ''
        Agent skills by name, each a directory holding a `SKILL.md`. Each is
        linked to ~/.agents/skills/<name>, and ~/.claude/skills/<name> links to
        that. Per skill rather than whole directories, so a skill installed by
        hand beside them still has somewhere writable to go.
      '';
    };

    dotlink = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Whether to install `dotlink`, a CLI for symlinking project dotfiles
          overlays into Git and Jujutsu workspaces.
        '';
      };

      package = lib.mkOption {
        type = lib.types.package;
        default = pkgs.callPackage ./tools/dotlink { };
        defaultText = lib.literalExpression "pkgs.callPackage ./tools/dotlink { }";
        description = ''
          The `dotlink` package to install and expose to downstream modules.
        '';
      };
    };
  };

  config = lib.mkIf cfg.enable {
    # install.sh's apt line, less the packages home-manager brings itself
    # (zsh comes with programs.zsh, vim with programs.vim).
    home.packages = with pkgs; [
      curl
      delta
      direnv
      fzf
      git
      ripgrep
      tmux
      unzip
      zip
      nixd
      lua-language-server
    ] ++ lib.optionals cfg.desktop.enable [
      emacs
      nerd-fonts.inconsolata
    ] ++ lib.optional cfg.dotlink.enable cfg.dotlink.package;

    fonts.fontconfig.enable = lib.mkIf cfg.desktop.enable true;

    # grilling and domain-modeling are not mine to invoke: grill-me and
    # grill-with-docs call them through the Skill tool.
    configenv.agentSkills = {
      grill-me = "${mattpocockSkills}/skills/productivity/grill-me";
      grill-with-docs = "${mattpocockSkills}/skills/engineering/grill-with-docs";
      grilling = "${mattpocockSkills}/skills/productivity/grilling";
      domain-modeling = "${mattpocockSkills}/skills/engineering/domain-modeling";
      ponytail = "${ponytailSkills}/skills/ponytail";
      ponytail-review = "${ponytailSkills}/skills/ponytail-review";
    };

    home.file = {
      ".vimrc".source = ./dotfiles/vimrc;
      ".ideavimrc".source = ./dotfiles/ideavimrc;
      ".tmux.conf".source = ./dotfiles/tmux.conf;
      ".gitconfig".source = ./dotfiles/gitconfig;
      ".config/jj/config.toml".source = ./dotfiles/config/jj/config.toml;
      ".config/nvim/init.lua".source = ./dotfiles/config/nvim/init.lua;
      # Placed under ~/.codex/hooks rather than using `programs.codex.hooks`,
      # which would make ~/.codex/hooks.json a read-only store symlink and
      # conflict with tools like herdr that write to hooks.json.
      ".codex/hooks/load-project-rules.py".source = ./dotfiles/hooks/load-project-rules.py;
    } // lib.optionalAttrs cfg.desktop.enable {
      # File by file, not directory by directory: emacs writes `custom.el` and
      # its own runtime files into ~/.config/emacs, and VSCode writes settings
      # into ~/.config/Code/User, and neither can do that under a read-only
      # store symlink. `early-init.el` sends the two big trees straight.el
      # would otherwise put there to ~/.local/state and ~/.cache.
      #
      # ~/.config/emacs, not ~/.emacs.d: emacs prefers ~/.emacs.d whenever it
      # exists, so a stray one shadows everything linked here.
      ".config/emacs/early-init.el".source = ./dotfiles/config/emacs/early-init.el;
      ".config/emacs/init.el".source = ./dotfiles/config/emacs/init.el;
      ".config/Code/User/keybindings.json".source = ./dotfiles/config/VSCode/keybindings.json;
      # rsync -F is used to back up my full desktop home directory.
      ".rsync-filter".source = ./dotfiles/rsync-filter;
      # The terminal palette `dotfiles/oh-my-zsh/custom/settings.zsh` activates
      # with `base16_chalk`, pinned here because nixpkgs does not package it -
      # only `base16-schemes` and `base16-shell-preview`.
      ".config/base16-shell".source = pkgs.fetchFromGitHub {
        owner = "chriskempson";
        repo = "base16-shell";
        rev = "588691ba71b47e75793ed9edfcfaa058326a6f41";
        hash = "sha256-X89FsG9QICDw3jZvOCB/KsPBVOLUeE7xN3VCtf0DD3E=";
      };
    } // lib.concatMapAttrs (name: src: {
      ".agents/skills/${name}".source = src;
      ".claude/skills/${name}".source = config.lib.file.mkOutOfStoreSymlink
        "${config.home.homeDirectory}/.agents/skills/${name}";
    }) cfg.agentSkills;

    # vim: the wrapper and the plugin set, beside the `vimrc` that asks for
    # them. `packageConfigurable` is the terminal build rather than the
    # default `vim-full`, whose GUI closure a headless machine has no use for.
    #
    # THE PLUGINS ARE DECLARED HERE, not read from `vimrc`: nix cannot see
    # inside a vimscript file, and `vimPlugins` normalizes upstream names.
    # home-manager adds `vim-sensible` to whatever
    # this list holds, as the baseline `vimrc`'s own settings win over.
    #
    # `vimrc` IS STILL READ, and `extraConfig` is what reads it. The module
    # wraps the binary as `vim -u <generated vimrc>`, and `-u` makes vim skip
    # the account's own file, so the generated one sources it back.
    # `packloadall` goes first because these plugins arrive through vim's
    # package mechanism, which vim applies AFTER the vimrc, while `vimrc` runs
    # `colorscheme base16-chalk` during it.
    #
    # nixpkgs' vim plugin updater stamps `meta.license = unfree` on every
    # plugin whose licence it could not detect - base16-vim among
    # them - so a consumer of this module needs `nixpkgs.config.allowUnfree`.
    programs.vim = {
      enable = true;
      packageConfigurable = pkgs.vim;
      plugins = with pkgs.vimPlugins; [
        base16-vim
      ];
      extraConfig = ''
        packloadall
        if filereadable(expand('~/.vimrc'))
          source ~/.vimrc
        endif
      '';
    };

    programs.zsh = {
      enable = true;
      oh-my-zsh = {
        enable = true;
        theme = "jimpo";
        plugins = [ "git" "jj" "vi-mode" "fzf" "docker" "direnv" ];
        custom = "${./dotfiles/oh-my-zsh/custom}";
      };
    };

    home.sessionVariables.EDITOR = lib.mkDefault "vim";

    # Registered in `programs.codex.settings` (config.toml) instead of
    # `programs.codex.hooks` (hooks.json) so hooks.json remains writable.
    programs.codex.settings.hooks.SessionStart = [
      {
        matcher = "^(startup|resume|clear|compact|fork)$";
        hooks = [
          {
            type = "command";
            command = "${lib.getExe pkgs.python3} ${config.home.homeDirectory}/.codex/hooks/load-project-rules.py";
            statusMessage = "Loading project rules";
            additionalContextLimit = 0;
          }
        ];
      }
    ];

    # Inject project-level .agents/rules/*.md into both main Claude Code
    # sessions and spawned subagents. Downstream consumers (e.g., devbox)
    # should set `programs.claude-code = { enable = true; mutableSettings = true; }`.
    programs.claude-code.settings.hooks =
      let
        hook = {
          type = "command";
          command = "${lib.getExe pkgs.python3} ${./dotfiles/hooks/load-project-rules.py}";
          statusMessage = "Loading project rules";
        };
      in
      {
        SessionStart = [
          {
            hooks = [ hook ];
          }
        ];
        SubagentStart = [
          {
            hooks = [ hook ];
          }
        ];
      };
  };
}
