"""Record local build inputs and artifacts. Does not publish or query a live database."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parents[1]


def file_record(path):
    with path.open("rb") as source:
        digest = hashlib.file_digest(source, "sha256").hexdigest()
    return {"file": path.name, "bytes": path.stat().st_size, "sha256": digest}


def web_record(directory):
    if not (directory / "index.html").is_file():
        raise ValueError("Missing built Web entry point")
    files = sorted((p.relative_to(directory).as_posix(), file_record(p)["sha256"])
                   for p in directory.rglob("*") if p.is_file())
    digest = hashlib.sha256(json.dumps(files, separators=(",", ":")).encode()).hexdigest()
    package = json.loads((ROOT / "inv-admin-frontend/package.json").read_text("utf-8"))
    return {"package_version": package["version"], "file_count": len(files),
            "sorted_paths_and_hashes_sha256": digest}


def app_record(pubspec, badging):
    version = re.search(r"(?m)^version:\s*([0-9.]+)\+(\d+)\s*(?:#.*)?$", pubspec)
    package = re.search(r"(?m)^package: name='([^']+)' versionCode='(\d+)' versionName='([^']+)'", badging)
    abis = re.search(r"(?m)^native-code: (.+)$", badging)
    if not version or not package or not abis:
        raise ValueError("Missing Flutter version or APK metadata")
    if (package[3], package[2]) != version.groups():
        raise ValueError("APK version differs from pubspec.yaml")
    if package[1] != "com.csergy.app1":
        raise ValueError("Unexpected application ID")
    return {"application_id": package[1], "version": package[3], "build": int(package[2]),
            "abis": re.findall(r"'([^']+)'", abis[1])}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="Folder containing web/ and both local Go executables")
    parser.add_argument("--apk", type=Path, required=True)
    parser.add_argument("--firmware-build", type=Path, required=True)
    parser.add_argument("--aapt", default="aapt")
    parser.add_argument("--previous-android", required=True, help="Previous versionName+versionCode")
    args = parser.parse_args()
    out = args.output
    badging = subprocess.check_output([args.aapt, "dump", "badging", args.apk],
                                      encoding="utf-8", errors="replace")
    android = app_record((ROOT / "inv_app/pubspec.yaml").read_text("utf-8"), badging)
    previous = re.fullmatch(r"([0-9.]+)\+(\d+)", args.previous_android)
    if not previous or int(previous[2]) >= android["build"]:
        raise ValueError("Android build number must increase over the previous build")
    android["previous_version"] = args.previous_android
    desc = json.loads((args.firmware_build / "project_description.json").read_text("utf-8"))
    firmware = args.firmware_build / desc["app_bin"]
    # ESP-IDF application descriptor starts after the image and first segment headers.
    image = firmware.read_bytes()
    if (image[32:36] != bytes.fromhex("3254cdab")
            or image[48:80].split(bytes(1))[0].decode() != desc["project_version"]
            or image[80:112].split(bytes(1))[0].decode() != desc["project_name"]):
        raise ValueError("ESP application does not match its build metadata")
    migrations = sorted((ROOT / "database/migrations").glob("*.up.sql"))
    if not migrations:
        raise ValueError("No migration files found")

    def git(*flags):
        return subprocess.check_output(["git", *flags], cwd=ROOT).strip()

    data = {
        "scope": "local_build_only",
        "generated_utc": datetime.now(timezone.utc).isoformat(),
        "source": {"head": git("rev-parse", "HEAD").decode(),
                   "dirty": bool(git("status", "--porcelain", "--untracked-files=normal"))},
        "windows_binaries": [file_record(out / (name + ".exe"))
                             for name in ("business-api", "device-communication")],
        "web": web_record(out / "web"),
        "android": {**android, **file_record(args.apk)},
        "firmware_reference": {"project": desc["project_name"], "target": desc["target"],
                               "project_version": desc["project_version"], "file": firmware.name,
                               "bytes": len(image), "sha256": hashlib.sha256(image).hexdigest()},
        "database": {"applied_state": "not_checked", "baseline": file_record(ROOT / "database/schema.sql"),
                     "up_migrations": [file_record(p) for p in migrations]},
    }
    target = out / "release-manifest.json"
    temp = target.with_suffix(".json.tmp")
    temp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    temp.replace(target)
    print(target)


if __name__ == "__main__":
    main()
