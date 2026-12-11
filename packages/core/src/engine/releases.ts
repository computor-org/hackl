// Pinned llama.cpp prebuilt release for the managed install. Tag + per-flavor
// asset URL and sha256 are pinned from a specific ggml-org/llama.cpp release; the
// downloader refuses to install an asset whose sha256 does not match. sha256
// values are GitHub's published asset digests. Bump deliberately (re-fetch via
// `gh api repos/ggml-org/llama.cpp/releases/tags/<tag>` and update both fields).

export interface ReleaseAsset {
  name: string;
  url: string;
  sha256: string;
  // Further archives unpacked into the same folder (CUDA runtime libraries).
  extra?: ReleaseAsset[];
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
    "ubuntu-cuda-13.5-x64": {
      name: "llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz",
      sha256: "1ebb1a1c3a1bd818a7f8e626ce1722c29cfec232636425f0b5ae750e0d493116",
      extra: [{
        name: "cudart-llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz",
        url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/cudart-llama-b13171-bin-ubuntu-cuda-13.5-x64.tar.gz",
        sha256: "857bdea2a7756053af923f8773f994c2c249dd338c67a7708a3ba7c28e5b033f",
      }],
    },
    "ubuntu-cuda-12.8-x64": {
      name: "llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz",
      sha256: "cf3216ad10c759152cefae78fd99ed06c3463a0fbe0ca90d03acf237cf666742",
      extra: [{
        name: "cudart-llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz",
        url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/cudart-llama-b13171-bin-ubuntu-cuda-12.8-x64.tar.gz",
        sha256: "ae71fc04fd352174d58f64280ffec8fef0b082e78abab54cf32b711581878699",
      }],
    },
    "win-cuda-13.5-x64": {
      name: "llama-b13171-bin-win-cuda-13.5-x64.zip",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-win-cuda-13.5-x64.zip",
      sha256: "a3dda258640781774c571ad944708a854f8058970c5a64494c8e9af7d13b106a",
      extra: [{
        name: "cudart-llama-bin-win-cuda-13.5-x64.zip",
        url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/cudart-llama-bin-win-cuda-13.5-x64.zip",
        sha256: "c2bf4cc202bfbaaa7a0b75f5082457c3811326947bb216059b72839d844e9cba",
      }],
    },
    "win-cuda-12.4-x64": {
      name: "llama-b13171-bin-win-cuda-12.4-x64.zip",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-win-cuda-12.4-x64.zip",
      sha256: "eeb76673d161f9711eccc069628d922ed2e21447f9204908a8b51c48bf07207b",
      extra: [{
        name: "cudart-llama-bin-win-cuda-12.4-x64.zip",
        url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/cudart-llama-bin-win-cuda-12.4-x64.zip",
        sha256: "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6",
      }],
    },
    "win-vulkan-x64": {
      name: "llama-b13171-bin-win-vulkan-x64.zip",
      url: "https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-win-vulkan-x64.zip",
      sha256: "71436f810fce3195ce5f90603184cc14da31f5401c60d1624ef8c723ff74a0cd",
    },
  },
};
