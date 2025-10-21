FROM archlinux:latest

# Update system and install base-devel and git (required for yay)
RUN pacman -Syu --noconfirm && \
    pacman -S --noconfirm base-devel git sudo

# Create a non-root user for building AUR packages
RUN useradd -m -G wheel -s /bin/bash builder && \
    echo '%wheel ALL=(ALL) NOPASSWD: ALL' >> /etc/sudoers

# Switch to builder user
USER builder
WORKDIR /home/builder

# Install yay (AUR helper)
RUN git clone https://aur.archlinux.org/yay.git && \
    cd yay && \
    makepkg -si --noconfirm && \
    cd .. && \
    rm -rf yay

# Install crush
RUN yay -S --noconfirm crush-bin

# Switch back to root for final setup
USER root

# Set working directory
WORKDIR /workspace

# Default command
CMD ["/bin/bash"]
