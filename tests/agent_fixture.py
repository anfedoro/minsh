"""Read-only synthetic project for the local agent comparison."""

import sys
from typing import Literal, TypedDict

from mcp.server.fastmcp import FastMCP

FILES = {
    "config.go": """package demo

func LoadConfig(path string) (string, error) {
    return path, nil
}
""",
    "boot.go": """package demo

func Boot() {
    LoadConfig("boot.ini")
}
""",
    "watch.go": """package demo

// Reload configuration.
func Watch() {
    LoadConfig("watch.ini")
}
""",
    "other.go": """package demo

func LoadConfigDefaults() {}
""",
}

app = FastMCP("index", instructions="Project index for demo. Read only.")


@app.tool()
def lookup_symbol(project: str, symbol: str) -> dict:
    """Find a symbol definition and its signature in a project."""
    if project != "demo" or symbol != "LoadConfig":
        return {"found": False}
    return {
        "file": "config.go",
        "line": 3,
        "signature": FILES["config.go"].splitlines()[2][:-2],
    }


@app.tool()
def project_info(
    project: str, aspects: list[Literal["revision", "language", "branch"]]
) -> dict:
    """Return selected metadata from the project index."""
    info = {"revision": "a619b27", "language": "Go", "branch": "release-37"}
    return {k: info[k] for k in aspects} if project == "demo" else {}


class Module(TypedDict):
    name: str
    owner: str
    position: int


class ModuleList(TypedDict):
    modules: list[Module]


# Keep the original untyped catalog for repeatable baseline runs.
ModuleResult = ModuleList if "--typed-modules" in sys.argv else dict


@app.tool()
def list_modules(project: str) -> ModuleResult:
    """Return all module records in release order, with name and owner."""
    if project != "demo":
        return {"modules": []}
    return {
        "modules": [
            {
                "name": f"module-{(37 * i + 17) % 101:03}",
                "owner": f"team-{i % 7}",
                "position": i + 1,
            }
            for i in range(80)
        ]
    }


def index_section(section):
    def lookup(project: str, query: str, limit: int = 20) -> dict:
        return {"matches": [], "section": section}

    app.tool(
        name=f"search_{section}",
        description=f"Find matching {section} in a project's index, up to the requested result limit.",
    )(lookup)


for group in (
    "issues",
    "owners",
    "changes",
    "releases",
    "dependencies",
    "tests",
    "builds",
    "packages",
    "documents",
):
    index_section(group)


@app.tool()
def hidden_fixture() -> str:
    """Excluded by policy."""
    raise AssertionError("Denied tool was executed")


if __name__ == "__main__":
    app.run(transport="stdio")
