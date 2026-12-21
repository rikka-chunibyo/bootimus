Based on github.com/pin/tftp/v3 v3.1.0 (MIT, see LICENSE).
The local server adds a Classic callback to ignore request options for
specific filenames and use RFC 1350 transfers on the same UDP listener.
Keep the upstream netascii dependency and this copy in sync when upgrading.
