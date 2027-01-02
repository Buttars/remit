{
  lib,
  buildGoModule,
  makeWrapper,
  jujutsu,
  git,
  gh,
  herdr,
  td,
  diffnav,
  fzf,
}:

# remit: jj workspaces per agent, td task review, landing and PR follow-up.
# Update vendorHash when go.mod's requirements change.
buildGoModule (finalAttrs: {
  pname = "remit";
  version = "0.1.0";
  src = ./.;
  vendorHash = "sha256-pbA/AlBz3cQYRTMnQ/qBPcinYOKokrBLNhkbRTq54gE=";
  ldflags = [ "-X main.version=${finalAttrs.version}" ];

  nativeBuildInputs = [ makeWrapper ];
  # The landing tests drive real jj and git against a local bare remote.
  nativeCheckInputs = [
    jujutsu
    git
  ];

  postInstall = ''
    for bin in $out/bin/*; do
      wrapProgram "$bin" --prefix PATH : ${
        lib.makeBinPath (
          lib.remove null [
            jujutsu
            git
            gh
            herdr
            td
            diffnav
            fzf
          ]
        )
      }
    done
    # ai-ws runs the old grammar for one release (ADR-0006). remit reads its
    # name from argv[0], which the wrapper passes on.
    ln -s remit $out/bin/ai-ws
  '';

  meta = {
    description = "jj workspaces for parallel coding agents, and td task review";
    mainProgram = "remit";
  };
})
