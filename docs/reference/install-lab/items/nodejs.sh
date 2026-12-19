set -eu
case $(uname -m) in
x86_64) arch=x64 ;;
aarch64) arch=arm64 ;;
*) echo "unsupported machine $(uname -m)"; exit 1 ;;
esac
# The official binary links libatomic.so.1, which the cloud image lacks.
if ! dpkg -s libatomic1 >/dev/null 2>&1; then
	apt-get -o DPkg::Lock::Timeout=300 update
	apt-get -o DPkg::Lock::Timeout=300 install -y --no-install-recommends libatomic1
fi
cd /tmp
base=https://nodejs.org/dist/latest
curl -fsSLO "$base/SHASUMS256.txt"
f=$(grep -o "node-v[0-9.]*-linux-$arch\.tar\.gz" SHASUMS256.txt | head -n 1)
curl -fsSLO "$base/$f"
grep " $f\$" SHASUMS256.txt | sha256sum -c -
tar -xzf "$f" -C /usr/local --strip-components=1 --no-same-owner
rm -f "$f" SHASUMS256.txt
node --version
npm --version
npm install -g npm@latest
node --version
npm --version
