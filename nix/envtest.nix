# The binaries controller-runtime's envtest needs to start an API server, for
# tests that run controllers against a real one. Point KUBEBUILDER_ASSETS at
# this directory.
{ pkgs }:
pkgs.linkFarm "envtest-assets" [
  {
    name = "kube-apiserver";
    path = "${pkgs.kubernetes}/bin/kube-apiserver";
  }
  {
    name = "etcd";
    path = "${pkgs.etcd}/bin/etcd";
  }
]
