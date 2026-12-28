{
  description = "jj workspaces for parallel coding agents, and td task review";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: {
        # nixpkgs' td is Treasure Data's CLI, not marcus/td, so td is left to
        # the user's PATH here. Consumers with a marcus/td package should call
        # package.nix themselves and pass it in.
        default = pkgs.callPackage ./package.nix { td = null; };
      });

      # The same checks CI runs before a change merges (docs/design/testing.md).
      checks = forAllSystems (
        pkgs:
        let
          package = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
          goCheck =
            name: command:
            package.overrideAttrs {
              pname = "remit-${name}";
              buildPhase = "runHook preBuild; runHook postBuild";
              doCheck = true;
              checkPhase = ''
                runHook preCheck
                ${command}
                runHook postCheck
              '';
              installPhase = "touch $out";
              postInstall = "";
            };
        in
        {
          build = package;
          vet = goCheck "vet" "go vet ./...";
          race = goCheck "race" "go test -race ./...";
        }
      );

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.jujutsu
            pkgs.git
          ];
        };
      });
    };
}
