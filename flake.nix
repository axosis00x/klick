{
  description = "klick keyboard sounds for Linux desktops";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      packageFor = system:
        let pkgs = import nixpkgs { inherit system; };
        in pkgs.buildGoModule {
          pname = "klick";
          version = builtins.replaceStrings [ "\n" ] [ "" ] (builtins.readFile ./version);
          src = ./.;
          vendorHash = null;
          subPackages = [ "cmd/klick" ];
          postInstall = ''
            mkdir -p $out/share/klick/soundpacks
            cp -r assets/soundpacks/. $out/share/klick/soundpacks/
          '';
          nativeBuildInputs = [ pkgs.makeWrapper ];
          postFixup = ''
            wrapProgram $out/bin/klick \
              --prefix PATH : ${pkgs.lib.makeBinPath [ pkgs.pipewire pkgs.pulseaudio ]} \
              --set KLICK_DATA_DIR $out/share/klick/soundpacks
          '';
          meta = with pkgs.lib; {
            description = "Keyboard sound effects for Linux desktops";
            homepage = "https://github.com/axosis00x/klick";
            license = licenses.mit;
            platforms = platforms.linux;
            mainProgram = "klick";
          };
        };
    in {
      packages = forAllSystems (system: {
        default = packageFor system;
        klick = packageFor system;
      });
      nixosModules.default = { pkgs, ... }: {
        environment.systemPackages = [ self.packages.${pkgs.system}.default ];
      };
      homeModules.default = { config, lib, pkgs, ... }:
        let enabled = config.programs.klick.enable;
        in {
          options.programs.klick.enable = lib.mkEnableOption "klick keyboard sounds";
          config = lib.mkIf enabled {
            home.packages = [ self.packages.${pkgs.system}.default ];
          };
        };
    };
}
