// Pinned llama.cpp prebuilt release for the managed install. Tag + per-flavor
// asset URL and sha256 are pinned from a specific ggml-org/llama.cpp release; the
// downloader refuses to install an asset whose sha256 does not match. sha256
// values are GitHub's published asset digests. Bump deliberately (re-fetch via
// `gh api repos/ggml-org/llama.cpp/releases/tags/<tag>` and update both fields).

export interface ReleaseAsset {
  name: string;
  url: string;
  sha256: string;
}

export interface ReleaseTable {
  tag: string;
  assets: Record<string, ReleaseAsset>; // keyed by flavor, e.g. "ubuntu-vulkan-x64"
}

export const LLAMACPP_RELEASE: ReleaseTable = {
  tag: "b13171",
  assets: {
    "macos-arm64": {
      name: "llama-b13171-bin-macos-arm64.tar.gz",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-macos-arm64.tar.gz",
      sha256: "2aabc6be47f7287c30c734c6af2118a765b8e1db17bde84af3a34c134561d84b",
    },
    "macos-x64": {
      name: "llama-b13171-bin-macos-x64.tar.gz",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-macos-x64.tar.gz",
      sha256: "bae9cd399cb4d676a85c736edbc7c0ef4e186a5be615efd0b8d17bdaaff04b86",
    },
    "ubuntu-vulkan-x64": {
      name: "llama-b13171-bin-ubuntu-vulkan-x64.tar.gz",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-ubuntu-vulkan-x64.tar.gz",
      sha256: "40233e459624654c2d05cc4e43df51c3072be4ac255e3d83e69380fe1a2708b0",
    },
    "win-vulkan-x64": {
      name: "llama-b13171-bin-win-vulkan-x64.zip",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-win-vulkan-x64.zip",
      sha256: "71436f810fce3195ce5f90603184cc14da31f5401c60d1624ef8c723ff74a0cd",
    },
  },
};
