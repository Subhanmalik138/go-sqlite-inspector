#!/usr/bin/env python3
"""Regenerate the test fixture databases in this directory.

Run from the repository root:  python3 testdata/generate_fixtures.py

The fixtures are committed so `go test ./...` works without Python, but this
script documents exactly how they were built and lets anyone rebuild them
after a format change.
"""
import os
import sqlite3

HERE = os.path.dirname(os.path.abspath(__file__))


def fresh(path):
    if os.path.exists(path):
        os.remove(path)
    return sqlite3.connect(path)


def basic():
    db = fresh(os.path.join(HERE, "basic.db"))
    db.execute(
        "CREATE TABLE users ("
        "  id INTEGER PRIMARY KEY,"
        "  name TEXT NOT NULL,"
        "  age INTEGER,"
        "  score REAL,"
        "  bio BLOB,"
        "  nick TEXT"
        ")"
    )
    db.execute("CREATE INDEX idx_users_name ON users(name)")
    db.execute("CREATE VIEW adult_users AS SELECT * FROM users WHERE age >= 18")
    db.execute("CREATE TABLE empty_table (id INTEGER PRIMARY KEY, note TEXT)")
    rows = [
        (1, "Ada Lovelace", 36, 9.5, b"\x00\x01\x02\xff", "ada"),
        (2, "Alan Turing", 41, 8.25, None, None),
        (3, "Grace Hopper", 85, 10.0, b"hello", "grace"),
        (4, "Björk Guðmundsdóttir", 0, -0.5, b"", ""),
        (5, "Edsger Dijkstra", -1, 1e300, b"\xde\xad\xbe\xef" * 8, None),
    ]
    db.executemany("INSERT INTO users VALUES (?, ?, ?, ?, ?, ?)", rows)
    db.commit()
    db.close()


def types():
    db = fresh(os.path.join(HERE, "types.db"))
    db.execute(
        "CREATE TABLE vals ("
        "  id INTEGER PRIMARY KEY,"
        "  v_int INTEGER,"
        "  v_real REAL,"
        "  v_text TEXT,"
        "  v_blob BLOB"
        ")"
    )
    rows = [
        (1, 0, 0.0, "", b""),
        (2, 1, -1.5, "x", b"\x00"),
        (3, 127, 3.141592653589793, "hello world", b"\x01\x02\x03"),
        (4, -128, 1e-300, "ünïcödé ✓", bytes(range(256))),
        (5, 32767, 2.5e10, "a" * 100, b"z" * 300),
        (6, -32768, -0.0, "tab\tnewline\n", None),
        (7, 8388607, 1.7976931348623157e308, "emoji 🎉", b"\xff" * 1000),
        (8, -8388608, 5e-324, "quote 'single' \"double\"", None),
        (9, 2147483647, 0.1, "back\\slash", b"blob"),
        (10, -2147483648, 123456789.123456789, "trailing ", None),
        (11, 1099511627775, -987654321.5, "  leading", b"\x00" * 64),
        (12, -1099511627776, 42.0, "NULL", None),
        (13, 9223372036854775807, 1.0, "max int64", None),
        (14, -9223372036854775808, -1.0, "min int64", None),
    ]
    db.executemany("INSERT INTO vals VALUES (?, ?, ?, ?, ?)", rows)
    db.commit()
    db.close()


def big():
    # Small pages so the table grows interior b-tree pages and the long
    # values spill onto overflow pages.
    db = fresh(os.path.join(HERE, "big.db"))
    db.execute("PRAGMA page_size = 1024")
    db.execute("CREATE TABLE logs (id INTEGER PRIMARY KEY, msg TEXT, data BLOB)")
    db.execute("CREATE INDEX idx_logs_msg ON logs(msg)")
    for i in range(1, 501):
        db.execute(
            "INSERT INTO logs VALUES (?, ?, ?)",
            (i, "event-%04d" % i, b"chunk-%d-" % i + bytes([i % 256]) * 40),
        )
    # One row with a payload far larger than a page: forces overflow.
    db.execute(
        "INSERT INTO logs VALUES (?, ?, ?)",
        (501, "X" * 9000, b"Y" * 7000),
    )
    db.commit()
    db.close()


def utf16():
    db = fresh(os.path.join(HERE, "utf16.db"))
    db.execute("PRAGMA encoding = 'UTF-16le'")
    db.execute("CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT, body TEXT)")
    db.executemany(
        "INSERT INTO notes VALUES (?, ?, ?)",
        [
            (1, "Hello", "plain ascii"),
            (2, "Ünïcodé", "emoji 🎉 and CJK 汉字"),
        ],
    )
    db.commit()
    db.close()


if __name__ == "__main__":
    basic()
    types()
    big()
    utf16()
    print("fixtures regenerated")
