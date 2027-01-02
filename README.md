# Baant

Share files with the people around you without uploading them anywhere. Baant cuts a file into pieces and passes them straight from computer to computer.
*Baant* (बाँट) comes from the Hindi word for sharing out.

![Six steel plates on a green table. Pieces of one file, drawn as sweets, pass from plate to plate](docs/screenshot.png)

> **Rebuilt.** This began in March 2026 as a "P2P academic library". Its README called it decentralized, but every file went through one server. It was rebuilt from scratch on 1 January 2027 with AI help (Claude), this time with real peers.

## Try it

**[Open the demo](https://baant-demo.onrender.com)**. It sleeps when nobody uses it, so the first visit can take up to a minute.

It shows six **simulated** students. They run the same code as the real program, with a slowed-down network in between. A file is a slab of sweet on a plate. It is cut into pieces, every piece has the colour of the student who sent it, and a full plate can be read again. Take someone offline, or make them send damaged pieces, and watch the others cope. To run it yourself, with Go 1.25 or newer:

```
go run ./cmd/demo
```

Open http://localhost:3000.

## Use it for real

Download the program for Windows, Linux or Mac from [Releases](https://github.com/Arpan7125/baant/releases/latest), or build it with `go build ./cmd/baant`. The commands below call it `baant`. On Windows, rename the download to `baant.exe` and type `.\baant`. On Linux and Mac, rename it to `baant`, run `chmod +x baant` once and type `./baant`. The ID for `baant get` is the whole one that the search shows.

One computer keeps the list of who has what. It prints the address that the others need:

```
baant tracker
```

Everyone else shares a folder, searches and fetches:

```
baant share  -tracker http://192.168.1.10:7070 -dir notes -name Asha
baant search -tracker http://192.168.1.10:7070 physics
baant get    -tracker http://192.168.1.10:7070 463a0f09…
```

You can set `BAANT_TRACKER` instead of typing the address each time. The firewall must let other computers reach the program. On Windows, allow it on private networks when asked.

## How it works

- **The tracker** knows names, file sizes and addresses. It never sees a file. Peers say hello every 30 seconds and disappear from the list after 90 seconds of silence.
- **A file ID** is a SHA-256 hash that covers the size and the hash of every piece. With the right ID you get exactly the right file, whoever sends it.
- **Every piece is checked** before it is saved. A peer that sends two damaged pieces is left alone for a while.
- **The rarest piece goes first**, so that a file survives when its first owner leaves. You pass on what you have while you are still fetching the rest.
- **Interrupted downloads go on** where they stopped. What is already on disk is checked again first.
- **Fetching shares one file.** `baant get` passes on only the file it is fetching. Everything else in the folder stays private. `baant share` offers the whole folder.
- **Announcements are signed** (Ed25519), so nobody can change or remove somebody else's entry while the tracker runs. The tracker lists the address a message came from, not one the sender claims.
- **File names from others** are cleaned, so that a name cannot point outside your folder, and nothing of yours is replaced.

The program and the demo server are written in Go with the standard library only. The 3D table on the demo page uses [three.js](https://threejs.org) ([MIT](internal/demo/web/three-license.txt)). Its source is in `internal/demo/scene`, and the built file is checked in, so Go needs no Node. To change it: `npm ci && npm run build` in that folder. The font is [Baloo 2](https://fonts.google.com/specimen/Baloo+2), under the Open Font License.

## Limits

- It works on one network, such as a hostel, a lab or a home. It does not get through home routers over the internet.
- If the tracker stops, running downloads go on with the peers they know, but nobody can find new ones.
- Transfers are not encrypted, and everyone who reaches the tracker can see and fetch everything that is shared. Share only what you may give away.
- The ID proves that a file is complete and unchanged. It does not prove that the file is harmless or what its name says.
- Messages to the tracker are signed but not encrypted. Someone who listens on the network and waits for the tracker to restart could repeat a recent one and appear under another name for a few minutes. Files stay safe, because every piece is checked.
- The clocks of all computers must be right to within ten minutes.
- A 4 MB piece has to arrive within a minute, so large files need a connection of about 0.6 Mbit/s or more.
- Downloads that you give up leave a `.part` file in the hidden `.baant` folder. Delete it to get the space back.
- Only files directly in the folder are shared, up to 500 of them and 16 GB each. Hidden files and subfolders are left out.

## Tests

```
go test ./...
```

They run real peers over real connections: students swapping pieces, damaged pieces, a source that leaves halfway, interrupted downloads, silent peers, forged and repeated announcements, and harmful file names. GitHub runs them on Linux and Windows, with Go's race detector on Linux.
