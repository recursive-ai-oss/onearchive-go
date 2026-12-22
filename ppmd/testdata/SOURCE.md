# Test data

PPMd streams written by 7-Zip 26.05 (`7zz`, run as a program) from content that `sample` in `ppmd_test.go`
generates, so the content is not stored. They are the data of the archive entry 7-Zip wrote, without the
archive around it (and without the 2-byte header, for zip). Same licence as this repository.

| File | Content | Command | SHA-256 |
|---|---|---|---|
| h-small.ppmd | sample(60000, 11) | `7zz a -t7z -mhc=off -ms=off -m0=PPMd:o=32:mem=65536b -mx=5` | 88c7db191e408c47dfe3115228591aff4d6cab65bb42902d83f24552b92c5335 |
| i-restart.ppmd | sample(450000, 12) | `7zz a -tzip -mm=PPMd:o=16:mem=1m -mx=5` | b01b0c697dd17ab97fe0a361bea8f02ae5024c46d6770960e078f5028e47d269 |
| i-cutoff.ppmd | sample(450000, 12) | `7zz a -tzip -mm=PPMd:o=16:mem=1m -mx=9` | 28b1adb2871c2d94b48497a61b640ba7be995b16a8be395d06856ed4544b2d83 |
