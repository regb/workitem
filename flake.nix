{
  description = "Wi short-lived development tasks";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-darwin" ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      perSystem = system:
        let
          pkgs = import nixpkgs { inherit system; };
          # A dirty Git tree still identifies its base commit. A non-Git source
          # has unknown identity; never invent a revision or release label.
          revision = self.rev or (nixpkgs.lib.removeSuffix "-dirty" (self.dirtyRev or ""));
          modified = if self ? rev then "false" else "true";
          version = "unstable-${if revision == "" then "unknown" else builtins.substring 0 12 revision}${if modified == "true" then "-dirty" else ""}";
          # The browser client for `wi web`, built from web/package-lock.json.
          # Git ignores its output, so the binary embeds it from here.
          webClient = pkgs.buildNpmPackage {
            pname = "wi-web-client";
            inherit version;
            src = self;
            nodejs = pkgs.nodejs_24;
            npmRoot = "web";
            npmDeps = pkgs.importNpmLock { npmRoot = ./web; };
            npmConfigHook = pkgs.importNpmLock.npmConfigHook;
            # Vite writes to internal/web/dist/app, outside web/.
            buildPhase = ''
              runHook preBuild
              (cd web && npm run build)
              runHook postBuild
            '';
            installPhase = ''
              runHook preInstall
              cp -r internal/web/dist/app "$out"
              runHook postInstall
            '';
          };
          wi = pkgs.buildGo126Module {
            pname = "wi";
            inherit version;
            src = self;
            vendorHash = "sha256-C1KRpxFdFivnmAHgTUBDUnXxfYEN26MG0brEgaVYH/Q=";
            subPackages = [ "cmd/wi" "cmd/wi-github" "cmd/wi-usage" ];
            preBuild = ''
              cp -r ${webClient} internal/web/dist/app
              chmod -R u+w internal/web/dist/app
            '';
            ldflags = [
              "-s" "-w"
              "-X=github.com/regb/workitem/internal/version.sourceRevision=${revision}"
              "-X=github.com/regb/workitem/internal/version.sourceModified=${modified}"
            ];
            # The builds wi puts in slots of other platforms, next to it. They
            # are stripped already, and this platform's tools do not know them.
            postBuild = ''
              sh scripts/build-slots "$NIX_BUILD_TOP" -ldflags "''${ldflags[*]}"
            '';
            postInstall = ''
              install -m 0755 "$NIX_BUILD_TOP"/wi-*-* "$out/bin/"
            '';
            dontStrip = true;
            # Tests need more than a build sandbox gives: CI runs them in the
            # development shell.
            doCheck = false;
            meta = {
              description = "Short-lived development tasks built on Git, Pi, and tmux";
              homepage = "https://github.com/regb/workitem";
              license = pkgs.lib.licenses.mit;
              mainProgram = "wi";
              platforms = systems;
            };
          };
          testTools = with pkgs; [ git tmux fzf direnv nodejs ];
        in { inherit pkgs wi webClient testTools; };
    in {
      packages = forAllSystems (system: let p = perSystem system; in {
        default = p.wi;
        wi = p.wi;
        web-client = p.webClient;
      });
      apps = forAllSystems (system: let app = {
        type = "app";
        meta.description = "Wi CLI";
        program = "${self.packages.${system}.wi}/bin/wi";
      }; in { default = app; wi = app; });
      devShells = forAllSystems (system: let p = perSystem system; in {
        default = p.pkgs.mkShell {
          packages = [ p.pkgs.go_1_26 p.pkgs.buf ] ++ p.testTools;
        };
      });
    };
}
