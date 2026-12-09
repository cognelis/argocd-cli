"""Regenerate the wire descriptors from the pinned checkout (grpcio-tools==1.71.0)."""
import gzip
from pathlib import Path
import subprocess
import sys
import tempfile

import grpc_tools
from google.protobuf import descriptor_pb2
from grpc_tools import protoc


def generate(source):
    prefix = "github.com/argoproj/argo-cd/v3"
    gateway = "github.com/grpc-ecosystem/grpc-gateway"
    gogo = "github.com/gogo/protobuf"
    dependencies = [gateway, gogo, "k8s.io/api", "k8s.io/apimachinery", "k8s.io/apiextensions-apiserver"]
    modules = dict(line.split(" ", 1) for line in subprocess.check_output(
        ["go", "list", "-m", "-f", "{{.Path}} {{.Dir}}", *dependencies],
        cwd=source, text=True).splitlines())
    services = sorted(p for p in (source / "server").glob("*/*.proto") if "service " in p.read_text())
    with tempfile.TemporaryDirectory() as tmp:
        temp = Path(tmp)
        for name, target in [(prefix, source), *[(k, v) for k, v in modules.items() if k.startswith("k8s.io/")]]:
            link = temp / name
            link.parent.mkdir(parents=True, exist_ok=True)
            link.symlink_to(target, target_is_directory=True)
        includes = [temp, Path(grpc_tools.__file__).parent / "_proto",
                    Path(modules[gateway]) / "third_party/googleapis", modules[gogo]]
        out = temp / "api.pb"
        result = protoc.main(["protoc", *["-I" + str(p) for p in includes], "--include_imports",
                              "--descriptor_set_out=" + str(out),
                              *[prefix + "/" + str(p.relative_to(source)) for p in services]])
        if result:
            raise RuntimeError("could not compile upstream API schemas")
        files = descriptor_pb2.FileDescriptorSet.FromString(out.read_bytes())
    # HTTP bindings live in routes.json. Go-specific code generator options are not needed on the wire.
    excluded = {"google/api/annotations.proto", "google/api/http.proto",
                "google/protobuf/descriptor.proto", "gogoproto/gogo.proto"}
    wire = descriptor_pb2.FileDescriptorSet()
    for f in files.file:
        if f.name in excluded:
            continue
        d = wire.file.add()
        d.CopyFrom(f)
        d.DiscardUnknownFields()
        for name in list(d.dependency):
            if name in excluded:
                d.dependency.remove(name)
    return wire.SerializeToString(deterministic=True)


if __name__ == "__main__":
    out = Path(__file__).resolve().parents[1] / "native/api/wire.pb.gz"
    data = generate(Path(sys.argv[1]).resolve())
    with out.open("wb") as stream, gzip.GzipFile(fileobj=stream, filename="", mode="wb", mtime=0) as compressed:
        compressed.write(data)
