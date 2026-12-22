"""Materialize a checksum-pinned executable fixture from the checkout."""

def _vendored_file_impl(rctx):
    source = rctx.path(rctx.attr.src)
    rctx.watch(source)
    rctx.download(
        url = "file://" + str(source),
        output = "file/downloaded",
        sha256 = rctx.attr.sha256,
        executable = True,
    )
    rctx.file("file/BUILD.bazel", """
filegroup(
    name = "file",
    srcs = ["downloaded"],
    visibility = ["//visibility:public"],
)
""")

vendored_file = repository_rule(
    implementation = _vendored_file_impl,
    attrs = {
        "src": attr.label(allow_single_file = True, mandatory = True),
        "sha256": attr.string(mandatory = True),
    },
)
