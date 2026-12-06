"""Loads a pickle fixture and prints what it holds, so a Go test can prove a rewritten
file is still one Python reads. The classes in the fixture are not importable here, so
every global becomes a dummy object whose state is its attributes."""

import pickle
import sys


class Dummy:
    def __new__(cls, *args, **kwargs):
        return object.__new__(cls)

    def __setstate__(self, state):
        if isinstance(state, dict):
            self.__dict__.update(state)
        else:
            self.state = state


class Unpickler(pickle.Unpickler):
    def find_class(self, module, name):
        return Dummy


doc = Unpickler(sys.stdin.buffer).load()
if isinstance(doc, dict):
    print(doc.get("save_path", ""))
elif hasattr(doc, "torrents"):
    print(doc.torrents[0].save_path)
else:
    print(doc.save_path)
