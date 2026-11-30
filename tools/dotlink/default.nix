{ lib, buildGoModule, git, jujutsu }:

buildGoModule {
  pname = "dotlink";
  version = "0.1.0";
  src = ./.;
  vendorHash = null;
  nativeCheckInputs = [ git jujutsu ];

  meta = {
    description = "Symlink version-controlled dotfiles into Git and jj workspaces";
    mainProgram = "dotlink";
    platforms = lib.platforms.unix;
  };
}
