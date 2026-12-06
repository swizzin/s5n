"""Regenerates the pickle fixtures beside this script.

The protocol 0, 2 and 4 files are what the image's Python writes: Deluge 2.2.0 saves
TorrentManagerState with pickle.dump(..., protocol=2) (deluge/core/torrentmanager.py:977),
and the classes here are the same old-style objects, so the opcode stream is the one the
app produces. The protocol-4 file is protocol 2's object graph re-saved at 4, to prove the
walker drops frame headers; Deluge itself never writes one.

The two -py2 files are hand-built from the opcode spec (Lib/pickle.py), because no Python 2
is reachable here without a container, and Deluge 1.3's `cPickle.dump(state, state_file)`
(torrentmanager.py:739 at 1.3.15) used the default protocol 0 while a protocol-2 source
writes its str fields as BINSTRING. Each byte is commented with its opcode.

Run it with the Python the image ships:

    python3 internal/migrate/pickle/testdata/make_fixtures.py
"""

import os
import pickle


class TorrentState:  # the attributes Deluge's state carries, as an old-style object
    def __init__(self, torrent_id, save_path, paused):
        self.torrent_id = torrent_id
        self.save_path = save_path
        self.paused = paused
        self.queue = 0
        self.name = "Example.Release"


class TorrentManagerState:
    def __init__(self):
        self.torrents = []


def state(save_path):
    s = TorrentManagerState()
    s.torrents.append(TorrentState("0123456789abcdef0123456789abcdef01234567", save_path, False))
    return s


def py2_protocol0():
    # ( d p0 S'save_path' p1 S'<path>' p2 s S'paused' p3 I00 p4 s .
    return (
        b"(dp0\n"
        b"S'save_path'\n"
        b"p1\n"
        b"S'/home/seed/downloads/tv'\n"
        b"p2\n"
        b"s"
        b"S'paused'\n"
        b"p3\n"
        b"I00\n"
        b"p4\n"
        b"s."
    )


def py2_protocol2():
    path = b"/home/seed/downloads/tv"
    return (
        b"\x80\x02"  # PROTO 2
        b"c__main__\nTorrentState\n"  # GLOBAL __main__.TorrentState
        b"q\x00"  # BINPUT 0
        b")"  # EMPTY_TUPLE
        b"q\x01"  # BINPUT 1
        b"\x81"  # NEWOBJ
        b"q\x02"  # BINPUT 2
        b"}q\x03"  # EMPTY_DICT, BINPUT 3
        b"U\x09save_path"  # SHORT_BINSTRING "save_path"
        b"q\x04"  # BINPUT 4
        + bytes([ord("U"), len(path)]) + path +  # SHORT_BINSTRING <path>
        b"q\x05"  # BINPUT 5
        b"s"  # SETITEM
        b"U\x06paused"  # SHORT_BINSTRING "paused"
        b"q\x06"  # BINPUT 6
        b"\x89"  # NEWFALSE
        b"s"  # SETITEM
        b"b"  # BUILD
        b"."  # STOP
    )


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    write = lambda name, data: open(os.path.join(here, name), "wb").write(data)
    write("state-protocol0.bin", pickle.dumps(state("/home/seed/downloads/tv"), protocol=0))
    write("state-protocol2.bin", pickle.dumps(state("/home/seed/downloads/tv"), protocol=2))
    write("state-protocol4.bin", pickle.dumps(state("/home/seed/downloads/tv"), protocol=4))
    write("state-py2-protocol0.bin", py2_protocol0())
    write("state-py2-protocol2.bin", py2_protocol2())


if __name__ == "__main__":
    main()
