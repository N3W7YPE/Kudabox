(function () {
  function resultRegion() {
    return document.querySelector("#scan-result");
  }

  function clearResult() {
    var region = resultRegion();
    if (region) {
      region.textContent = "";
    }
  }

  function setScanStatus(message, isError) {
    var region = resultRegion();
    if (!region) {
      return;
    }
    region.textContent = "";
    var wrapper = document.createElement("div");
    wrapper.className = "scan-result";
    wrapper.setAttribute("data-scan-result", "");
    var text = document.createElement("p");
    text.className = isError ? "scan-error" : "scan-hint";
    if (isError) {
      text.setAttribute("role", "alert");
    }
    text.textContent = message;
    wrapper.appendChild(text);
    region.appendChild(wrapper);
  }

  function initScanForm() {
    var form = document.querySelector("form.scan-form");
    if (!form || form.dataset.scanBound === "1") {
      return;
    }
    form.dataset.scanBound = "1";

    var scanPhoto = form.querySelector("#scan_photo");
    var camera = form.querySelector("#scan_photo_camera");

    function failCameraSelection() {
      if (camera) {
        camera.value = "";
      }
      if (scanPhoto) {
        scanPhoto.value = "";
      }
      setScanStatus("Не удалось перенести фото с камеры. Выберите файл JPEG или PNG вручную.", true);
      if (scanPhoto) {
        scanPhoto.focus();
      }
    }

    if (camera && scanPhoto) {
      camera.addEventListener("change", function () {
        var files = camera.files;
        var file = files && files[0];
        if (!file) {
          return;
        }
        var transferred = false;
        try {
          if (typeof DataTransfer === "undefined" || !DataTransfer) {
            throw new Error("DataTransfer is unavailable");
          }
          var transfer = new DataTransfer();
          transfer.items.add(new File([file], file.name || "camera-photo.jpg", { type: file.type }));
          scanPhoto.files = transfer.files;
          transferred = !!(scanPhoto.files && scanPhoto.files.length > 0);
        } catch (err) {
          transferred = false;
        }
        if (!transferred) {
          failCameraSelection();
          return;
        }
        clearResult();
      });
    }

    if (scanPhoto) {
      scanPhoto.addEventListener("change", function () {
        if (camera) {
          camera.value = "";
        }
        clearResult();
      });
    }
  }

  document.addEventListener("DOMContentLoaded", initScanForm);
  document.addEventListener("htmx:afterSwap", initScanForm);
  if (document.readyState !== "loading") {
    initScanForm();
  }

  document.addEventListener("htmx:beforeSwap", function (event) {
    var xhr = event.detail && event.detail.xhr;
    if (!xhr) {
      return;
    }
    var contentType = xhr.getResponseHeader("Content-Type") || "";
    if (xhr.status >= 400 && contentType.indexOf("text/html") !== -1) {
      event.detail.shouldSwap = true;
      event.detail.isError = false;
    }
  });

  document.addEventListener("htmx:sendError", function () {
    setScanStatus("Ошибка отправки. Проверьте соединение и повторите отправку.", true);
  });
})();
